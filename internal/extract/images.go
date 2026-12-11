package extract

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"
	"golang.org/x/image/webp"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/warreth/miniflux-epub-bridge/internal/model"
)

const (
	maxImageWidth     = 460
	jpegQuality       = 78
	maxImagesPerPiece = 8
	maxImagePixels    = 40_000_000
	maxImageDimension = 12000
	minImageDimension = 20
)

// InlineImages downloads, converts and rewrites article images.
// Every kept image is a baseline grayscale JPEG no wider than 460px.
func (f *Fetcher) InlineImages(ctx context.Context, fragment, baseURL string, include bool) (string, []model.Image, error) {
	ctxNode := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(fragment), ctxNode)
	if err != nil {
		return "", nil, err
	}
	holder := &html.Node{Type: html.ElementNode, Data: "div"}
	for _, n := range nodes {
		holder.AppendChild(n)
	}
	base, _ := url.Parse(baseURL)
	if !include {
		removeAll(holder, "img", "picture", "source")
		return renderChildren(holder), nil, nil
	}

	type target struct {
		node *html.Node
		src  string
		alt  string
	}
	var targets []target
	urls := make([]string, 0, maxImagesPerPiece)
	seenURL := map[string]bool{}
	walkImages(holder, func(n *html.Node) {
		src := imageSource(n)
		if src == "" {
			return
		}
		ref, err := url.Parse(src)
		if err != nil {
			return
		}
		if base != nil {
			ref = base.ResolveReference(ref)
		}
		if ref.Scheme != "http" && ref.Scheme != "https" {
			return
		}
		absolute := ref.String()
		if !seenURL[absolute] {
			if len(urls) >= maxImagesPerPiece {
				return
			}
			seenURL[absolute] = true
			urls = append(urls, absolute)
		}
		targets = append(targets, target{node: n, src: absolute, alt: attr(n, "alt")})
	})

	processed := map[string]*model.Image{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, src := range urls {
		wg.Add(1)
		go func(src string) {
			defer wg.Done()
			img, err := f.processedImage(ctx, src)
			if err != nil {
				return
			}
			mu.Lock()
			processed[src] = img
			mu.Unlock()
		}(src)
	}
	wg.Wait()

	images := make([]model.Image, 0, len(processed))
	seenName := map[string]bool{}
	for _, t := range targets {
		img, ok := processed[t.src]
		if !ok {
			if t.node.Parent != nil {
				t.node.Parent.RemoveChild(t.node)
			}
			continue
		}
		if !seenName[img.Name] {
			copied := *img
			copied.Alt = t.alt
			images = append(images, copied)
			seenName[img.Name] = true
		}
		resetAttrs(t.node)
		t.node.Attr = []html.Attribute{
			{Key: "src", Val: img.Name},
			{Key: "alt", Val: t.alt},
			{Key: "width", Val: itoa(img.Width)},
			{Key: "height", Val: itoa(img.Height)},
		}
	}
	return renderChildren(holder), images, nil
}

func (f *Fetcher) processedImage(ctx context.Context, src string) (*model.Image, error) {
	key := src + "|v2|460|78"
	if f.cache != nil {
		if raw, ok := f.cache.GetBytes("images", key, ".jpg", 7*24*time.Hour); ok {
			if cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw)); err == nil {
				return imageAsset(src, raw, cfg.Width, cfg.Height), nil
			}
		}
	}
	raw, err := f.ImageBytes(ctx, src)
	if err != nil {
		return nil, err
	}
	jpegBytes, w, h, err := ConvertImage(raw)
	if err != nil {
		return nil, err
	}
	if f.cache != nil {
		_ = f.cache.PutBytes("images", key, ".jpg", jpegBytes)
	}
	return imageAsset(src, jpegBytes, w, h), nil
}

func imageAsset(src string, raw []byte, w, h int) *model.Image {
	sum := sha256.Sum256([]byte(src))
	return &model.Image{
		Name:      "images/" + hex.EncodeToString(sum[:8]) + ".jpg",
		MediaType: "image/jpeg",
		Data:      raw,
		Width:     w,
		Height:    h,
	}
}

// ConvertImage decodes JPEG, PNG, GIF or WebP and returns baseline grayscale JPEG.
func ConvertImage(raw []byte) ([]byte, int, int, error) {
	cfg, format, err := decodeConfig(raw)
	if err != nil {
		return nil, 0, 0, err
	}
	if cfg.Width < minImageDimension || cfg.Height < minImageDimension {
		return nil, 0, 0, errors.New("image is a tracking pixel or too small")
	}
	if cfg.Width > maxImageDimension || cfg.Height > maxImageDimension || cfg.Width*cfg.Height > maxImagePixels {
		return nil, 0, 0, errors.New("image dimensions are too large")
	}
	var src image.Image
	switch format {
	case "jpeg":
		src, err = jpeg.Decode(bytes.NewReader(raw))
	case "png":
		src, err = png.Decode(bytes.NewReader(raw))
	case "gif":
		src, err = gif.Decode(bytes.NewReader(raw))
	case "webp":
		src, err = webp.Decode(bytes.NewReader(raw))
	default:
		err = errors.New("unsupported image format")
	}
	if err != nil {
		return nil, 0, 0, err
	}
	bounds := src.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width < minImageDimension || height < minImageDimension {
		return nil, 0, 0, errors.New("image is too small")
	}
	if width > maxImageWidth {
		ratio := float64(maxImageWidth) / float64(width)
		width = maxImageWidth
		height = int(float64(height) * ratio)
		if height < 1 {
			height = 1
		}
	}
	if hasAlpha(src) {
		// Transparent pixels become paper white instead of black.
		opaque := image.NewRGBA(bounds)
		draw.Draw(opaque, bounds, image.NewUniform(color.White), image.Point{}, draw.Src)
		draw.Draw(opaque, bounds, src, bounds.Min, draw.Over)
		src = opaque
	}
	gray := image.NewGray(image.Rect(0, 0, width, height))
	if width == bounds.Dx() && height == bounds.Dy() {
		draw.Draw(gray, gray.Bounds(), src, bounds.Min, draw.Src)
	} else {
		draw.CatmullRom.Scale(gray, gray.Bounds(), src, bounds, draw.Src, nil)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, gray, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, 0, 0, err
	}
	return out.Bytes(), width, height, nil
}

func hasAlpha(img image.Image) bool {
	if opaque, ok := img.(interface{ Opaque() bool }); ok {
		return !opaque.Opaque()
	}
	return true
}

func decodeConfig(raw []byte) (image.Config, string, error) {
	switch {
	case len(raw) > 2 && raw[0] == 0xff && raw[1] == 0xd8:
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
		return cfg, "jpeg", err
	case len(raw) > 8 && string(raw[:8]) == "\x89PNG\r\n\x1a\n":
		cfg, err := png.DecodeConfig(bytes.NewReader(raw))
		return cfg, "png", err
	case len(raw) > 6 && (string(raw[:6]) == "GIF87a" || string(raw[:6]) == "GIF89a"):
		cfg, err := gif.DecodeConfig(bytes.NewReader(raw))
		return cfg, "gif", err
	case len(raw) > 12 && string(raw[:4]) == "RIFF" && string(raw[8:12]) == "WEBP":
		cfg, err := webp.DecodeConfig(bytes.NewReader(raw))
		return cfg, "webp", err
	default:
		return image.Config{}, "", errors.New("unknown image format")
	}
}

func walkImages(n *html.Node, fn func(*html.Node)) {
	if n.Type == html.ElementNode && n.Data == "img" {
		fn(n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkImages(c, fn)
	}
}

func imageSource(n *html.Node) string {
	for _, key := range []string{"src", "data-src", "data-original", "data-lazy-src", "data-url"} {
		if v := strings.TrimSpace(attr(n, key)); v != "" && !strings.HasPrefix(v, "data:") && !strings.HasPrefix(v, "blob:") {
			return v
		}
	}
	for _, key := range []string{"srcset", "data-srcset"} {
		if v := strings.TrimSpace(attr(n, key)); v != "" {
			first := strings.TrimSpace(strings.Split(v, ",")[0])
			if fields := strings.Fields(first); len(fields) > 0 {
				first = fields[0]
			}
			if first != "" && !strings.HasPrefix(first, "data:") {
				return first
			}
		}
	}
	return ""
}

func resetAttrs(n *html.Node) {
	n.Attr = nil
}

func removeAll(n *html.Node, tags ...string) {
	drop := map[string]bool{}
	for _, t := range tags {
		drop[t] = true
	}
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		for c := node.FirstChild; c != nil; {
			next := c.NextSibling
			if c.Type == html.ElementNode && drop[c.Data] {
				node.RemoveChild(c)
			} else {
				walk(c)
			}
			c = next
		}
	}
	walk(n)
}

func renderChildren(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		_ = html.Render(&b, c)
	}
	return strings.TrimSpace(b.String())
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
