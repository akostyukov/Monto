package main

import (
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestVideoFormats(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	if got := strings.Split(openFilter(), "\x00"); len(got) != 4 || got[1] != "*.mp4;*.mkv;*.mov;*.avi" || got[2]+got[3] != "" {
		t.Fatalf("unexpected open filter %q", got)
	}
	for _, tc := range []struct {
		from string
		want []string
	}{
		{".Mp4", []string{".mp4"}},
		{".mKV", []string{".mkv", ".mp4"}},
		{".Mov", []string{".mov", ".mp4"}},
		{".AVI", []string{".avi", ".mp4"}},
		{".webm", nil}, {"", nil},
	} {
		input := path("Камера" + tc.from)
		formats := exportFormats(input)
		if !slices.Equal(formats, tc.want) {
			t.Fatalf("formats for %q: %v, want %v", input, formats, tc.want)
		}
		if len(formats) > 0 {
			fields := strings.Split(saveFilters(formats), "\x00")
			if len(fields) != 2*len(tc.want)+2 || fields[len(fields)-2]+fields[len(fields)-1] != "" {
				t.Fatalf("bad filter terminator for %s: %q", input, fields)
			}
			for i, ext := range tc.want {
				if fields[2*i+1] != "*"+ext || !strings.Contains(fields[2*i], strings.ToUpper(ext[1:])) {
					t.Errorf("wrong option %d in %q", i, fields)
				}
				name, err := saveOutputPath(input, path("Съёмка 1.2.AVI.MOV"), uint32(i+1))
				if err != nil || name != path("Съёмка 1.2"+ext) {
					t.Errorf("option %d for %s: %q, %v", i, input, name, err)
				}
			}
		}
		if _, err := saveOutputPath(input, path("Новый файл"), uint32(len(tc.want)+1)); err == nil {
			t.Errorf("accepted unavailable option for %s", input)
		}
		for _, to := range []string{".MP4", ".mkv", ".MOV", ".avi", ".webm", ""} {
			r := exportRequest{input: input, output: path("Фрагмент" + to), source: image.Pt(160, 96),
				crop: image.Rect(0, 0, 160, 96), parts: []span{{0, 1}}, duration: 1}
			if err := r.validate(); (err == nil) != slices.Contains(tc.want, strings.ToLower(to)) {
				t.Errorf("validation %s → %s: %v", tc.from, to, err)
			}
		}
	}
}

func TestSaveOutputPath(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	input := path("Запись OBS.MkV")
	for _, tc := range []struct {
		name   string
		filter uint32
		want   string
	}{
		{"Запись OBS-cut.mkv", 2, "Запись OBS-cut.mp4"},
		{"Фрагмент", 1, "Фрагмент.mkv"},
		{"Фрагмент.MP4", 1, "Фрагмент.mkv"},
		{"Фрагмент.Mp4", 2, "Фрагмент.mp4"},
		{"Фрагмент.mKv.MP4", 1, "Фрагмент.mkv"},
		{"Версия 1.2", 2, "Версия 1.2.mp4"},
		{"Запись OBS.", 2, "Запись OBS.mp4"},
	} {
		got, err := saveOutputPath(input, path(tc.name), tc.filter)
		if err != nil || got != path(tc.want) {
			t.Errorf("%q, filter %d: got %q, %v, want %q", tc.name, tc.filter, got, err, path(tc.want))
		}
	}
}

func TestSaveOutputProtection(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	input := path("Запись.MKV")
	for _, name := range []string{input, path("Запись-cut.mkv"), path("Занято.mp4")} {
		if err := os.WriteFile(name, []byte("occupied"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	suggested, err := suggestedOutput(input, ".mkv")
	if err != nil || suggested != path("Запись-cut-2.mkv") {
		t.Fatalf("unexpected suggestion %q, %v", suggested, err)
	}
	for _, tc := range []struct {
		name   string
		filter uint32
	}{
		{"Запись.mp4", 1}, // Switching the filter would overwrite the source.
		{"Занято.mkv", 2}, // Check the final path, not the text in the dialog.
		{"Запись-cut", 1},
		{".mp4", 1},
		{"Новое", 0},
		{"Новое", 3},
	} {
		if got, err := saveOutputPath(input, path(tc.name), tc.filter); err == nil || got != "" {
			t.Errorf("accepted %q, filter %d: %q, %v", tc.name, tc.filter, got, err)
		}
	}
}
