package library

import (
	"path/filepath"
	"testing"
)

func TestTitleKey(t *testing.T) {
	cases := map[string]string{
		"Victorious March (Remastered 2009)": "victorious march",
		"Victorious March":                   "victorious march",
		"Once And For All (Bonus Track)":     "once and for all",
		"Гражданская Оборона - Всё Идёт":     "гражданская оборона всё идёт",
		"Ἐλθὲ, Κύριε (Elthe Kyrie)":          "ἐλθὲ κύριε",
	}
	for in, want := range cases {
		if got := TitleKey(in); got != want {
			t.Errorf("TitleKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFilters(t *testing.T) {
	live := []string{"Insanity's Crescendo (Live) | x", "Song | Anthems Of Rebellion CD 2 - Live Tracks", "Song (Live at Wacken) | x", "Song | MTV Unplugged"}
	for _, s := range live {
		if !liveRE.MatchString(s) {
			t.Errorf("not detected as live: %q", s)
		}
	}
	notLive := []string{"Live Without Regrets | Surtur Rising", "Dead And Alive | Dead And Alive", "Da Den Kristne Satte Livet Til | x"}
	for _, s := range notLive {
		if liveRE.MatchString(s) {
			t.Errorf("wrongly detected as live: %q", s)
		}
	}
	if !introRE.MatchString("Intro - Sumerian Cry (Part 1)") || introRE.MatchString("Introspection") {
		t.Error("intro regex")
	}
}

func TestFilePath(t *testing.T) {
	got := FilePath(filepath.FromSlash("/music"), `M:\Tiamat\1990 Sumerian Cry\01 - Intro.mp3`)
	want := filepath.FromSlash("/music/Tiamat/1990 Sumerian Cry/01 - Intro.mp3")
	if got != want {
		t.Fatalf("FilePath = %q, want %q", got, want)
	}
}

func TestF16(t *testing.T) {
	for bits, want := range map[uint16]float32{0x3c00: 1, 0xc000: -2, 0x3800: 0.5, 0x0000: 0, 0x7bff: 65504} {
		if got := f16([]byte{byte(bits), byte(bits >> 8)}); got != want {
			t.Errorf("f16(%#04x) = %v, want %v", bits, got, want)
		}
	}
}
