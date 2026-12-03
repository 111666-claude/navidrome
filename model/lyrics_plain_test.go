package model

import (
	"testing"

	. "github.com/onsi/gomega"
)

func TestPlainLyrics(t *testing.T) {
	g := NewWithT(t)

	t.Run("joins every line of every track with spaces", func(t *testing.T) {
		list := LyricList{
			Lyrics{Line: []Line{{Value: "hello world"}, {Value: "second line"}}},
			Lyrics{Line: []Line{{Value: "translation line"}}},
		}
		g.Expect(list.PlainLyrics()).To(Equal("hello world second line translation line"))
	})

	t.Run("drops blank lines and trims whitespace", func(t *testing.T) {
		list := LyricList{
			Lyrics{Line: []Line{{Value: "  first  "}, {Value: ""}, {Value: "   "}, {Value: "last"}}},
		}
		g.Expect(list.PlainLyrics()).To(Equal("first last"))
	})

	t.Run("keeps adjacent words across a line boundary", func(t *testing.T) {
		// A phrase split over two LRC lines must still tokenize as adjacent words.
		list := LyricList{
			Lyrics{Line: []Line{{Value: "the answer is"}, {Value: "blowing in the wind"}}},
		}
		g.Expect(list.PlainLyrics()).To(ContainSubstring("is blowing"))
	})

	t.Run("empty list yields empty text", func(t *testing.T) {
		g.Expect(LyricList{}.PlainLyrics()).To(BeEmpty())
		g.Expect((LyricList(nil)).PlainLyrics()).To(BeEmpty())
	})
}

func TestMediaFilePlainLyrics(t *testing.T) {
	g := NewWithT(t)

	t.Run("extracts text from the structured lyrics column", func(t *testing.T) {
		mf := MediaFile{Lyrics: `[{"lang":"xxx","line":[{"value":"scar tissue"},{"value":"that I wished"}],"synced":false}]`}
		g.Expect(mf.PlainLyrics()).To(Equal("scar tissue that I wished"))
	})

	t.Run("empty sentinel yields empty text", func(t *testing.T) {
		g.Expect(MediaFile{Lyrics: "[]"}.PlainLyrics()).To(BeEmpty())
		g.Expect(MediaFile{Lyrics: ""}.PlainLyrics()).To(BeEmpty())
	})

	t.Run("unparseable lyrics yield empty text", func(t *testing.T) {
		g.Expect(MediaFile{Lyrics: "{not json"}.PlainLyrics()).To(BeEmpty())
	})
}
