package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/warreth/miniflux-epub-bridge/internal/digest"
)

func (s *Server) handleOPDS(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.current()
	if !ok {
		http.Error(w, "bridge is not configured", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	api := s.apiFor(cfg)
	base := s.externalURL(r)
	token := cfg.Bridge.Token
	withToken := func(path string) string {
		u := base + path
		if token != "" {
			sep := "?"
			if strings.Contains(u, "?") {
				sep = "&"
			}
			u += sep + "token=" + url.QueryEscape(token)
		}
		return u
	}
	now := s.now().UTC()
	title := "Miniflux Bridge"
	var items []digest.CatalogItem
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q != "" {
		title = "Search: " + q
		resp, err := s.Builder.Catalog(ctx, api, cfg, "", q, 1, 30)
		if err == nil {
			items = append(items, resp.Items...)
		}
	} else {
		lists, err := s.Builder.Lists(ctx, api, cfg)
		if err == nil {
			for _, list := range lists.Lists {
				if len(items) >= 60 {
					break
				}
				u, err := url.Parse(list.URL)
				if err != nil {
					continue
				}
				listID := u.Query().Get("list")
				if list.Type == "digest" {
					resp, err := s.Builder.Catalog(ctx, api, cfg, listID, "", 1, 8)
					if err == nil && len(resp.Items) > 0 {
						items = append(items, resp.Items...)
					}
					continue
				}
				resp, err := s.Builder.Catalog(ctx, api, cfg, listID, "", 1, 20)
				if err == nil {
					items = append(items, resp.Items...)
				}
			}
		}
		if len(items) == 0 {
			// A single unread/starred call keeps OPDS useful if lists fails.
			resp, err := s.Builder.Catalog(ctx, api, cfg, "unread", "", 1, 20)
			if err == nil {
				items = append(items, resp.Items...)
			}
		}
	}

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opds="http://opds-spec.org/2010/catalog">` + "\n")
	b.WriteString("<id>urn:miniflux-bridge:opds</id>\n")
	b.WriteString("<title>" + xmlEsc(title) + "</title>\n")
	b.WriteString("<updated>" + now.Format(time.RFC3339) + "</updated>\n")
	b.WriteString(`<author><name>Miniflux Bridge</name></author>` + "\n")
	searchURL := base + "/opds?q={searchTerms}"
	if token != "" {
		searchURL += "&token=" + url.QueryEscape(token)
	}
	b.WriteString(`<link rel="self" type="application/atom+xml;profile=opds-catalog;kind=acquisition" href="` + xmlEsc(withToken("/opds")) + `"/>` + "\n")
	b.WriteString(`<link rel="search" type="application/atom+xml;profile=opds-catalog" href="` + xmlEsc(searchURL) + `"/>` + "\n")
	b.WriteString(`<link rel="start" type="application/atom+xml;profile=opds-catalog;kind=acquisition" href="` + xmlEsc(withToken("/opds")) + `"/>` + "\n")
	for _, item := range items {
		updated := now
		author := item.DetailAuthor
		if author == "" {
			author = "Miniflux"
		}
		b.WriteString("<entry>\n")
		b.WriteString("<title>" + xmlEsc(item.Title) + "</title>\n")
		b.WriteString("<id>urn:miniflux-bridge:item:" + xmlEsc(item.ID) + "</id>\n")
		b.WriteString("<updated>" + updated.Format(time.RFC3339) + "</updated>\n")
		b.WriteString("<author><name>" + xmlEsc(author) + "</name></author>\n")
		if item.Summary != "" {
			b.WriteString(`<summary type="text">` + xmlEsc(item.Summary) + "</summary>\n")
		}
		b.WriteString(`<link rel="http://opds-spec.org/acquisition/open-access" type="application/epub+zip" href="` +
			xmlEsc(withToken("/api/epub/"+url.PathEscape(item.ID)+".epub")) + `"/>` + "\n")
		b.WriteString("</entry>\n")
	}
	b.WriteString("</feed>\n")
	w.Header().Set("Content-Type", "application/atom+xml;profile=opds-catalog;kind=acquisition; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, b.String())
}

func xmlEsc(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	)
	return r.Replace(s)
}
