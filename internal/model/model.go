// Package model holds the content the EPUB builder renders.
package model

import "time"

// Book is one generated EPUB.
type Book struct {
	Title         string
	MetadataTitle string
	Creator       string
	Subtitle      string
	Language      string
	Date          time.Time
	GeneratedAt   time.Time
	Sections      []Section
	TotalMinutes  int
	ItemType      string
	ItemID        string
	Note          string
}

// Section groups items by feed.
type Section struct {
	Title string
	Items []Item
}

// Item is one Miniflux entry, possibly expanded into several pieces.
type Item struct {
	Title          string
	Author         string
	URL            string
	ReadingMinutes int
	Expanded       bool
	Pieces         []Piece
}

// Piece is one chapter: an article, a roundup intro, or a failed link.
type Piece struct {
	Title          string
	Byline         string
	SiteName       string
	URL            string
	HTML           string
	Text           string
	ReadingMinutes int
	Placeholder    string
	Images         []Image
}

// Image is a processed image ready to be written into the EPUB.
type Image struct {
	Name      string
	MediaType string
	Data      []byte
	Width     int
	Height    int
	Alt       string
}

// Placeholder reports whether the piece is a fetch-failure note.
func (p Piece) PlaceholderNote() bool { return p.Placeholder != "" }
