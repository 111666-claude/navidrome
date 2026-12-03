package model

import "strings"

// PlainLyrics concatenates every line of every lyrics track into a single space-separated text,
// which is what the optional lyrics full-text index stores. Timestamps, track kind and language
// metadata carry no searchable text and are dropped. Line boundaries become spaces so a phrase
// spanning two lines still tokenizes as adjacent words.
func (ll LyricList) PlainLyrics() string {
	var b strings.Builder
	for _, lyric := range ll {
		for _, line := range lyric.Line {
			text := strings.TrimSpace(line.Value)
			if text == "" {
				continue
			}
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(text)
		}
	}
	return b.String()
}

// PlainLyrics parses the media file's structured lyrics column and returns its searchable text.
// Unparseable or empty lyrics yield an empty string: such tracks simply have nothing to index.
func (mf MediaFile) PlainLyrics() string {
	if !mf.HasEmbeddedLyrics() {
		return ""
	}
	lyrics, err := mf.StructuredLyrics()
	if err != nil {
		return ""
	}
	return lyrics.PlainLyrics()
}
