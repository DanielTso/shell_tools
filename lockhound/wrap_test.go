package main

import (
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
)

func TestHardWrapAndWrapTextKeepOutputForOrdinaryText(t *testing.T) {
	hw := map[string][]string{
		"abcdefghij": {"abcd", "efgh", "ij"},
		"":           {""},
		"abc":        {"abc"},
		"日本語テキスト":    {"日本", "語テ", "キス", "ト"},
	}
	for in, want := range hw {
		got := hardWrap(in, 4)
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("hardWrap(%q, 4) = %q, want %q", in, got, want)
		}
	}
	wt := map[string][]string{
		"one two three four": {"one two", "three", "four"},
		"abcdefghij k":       {"abcd", "efgh", "ij k"},
		" lead word":         {" lead", "word"},
		"日本語テキスト a":          {"日本", "語テ", "キス", "ト a"},
	}
	for in, want := range wt {
		got := wrapText(in, 7)
		if in == "abcdefghij k" || in == "日本語テキスト a" {
			got = wrapText(in, 4)
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("wrapText(%q) = %q, want %q", in, got, want)
		}
	}
}

func hostileText() string {
	return "a" + strings.Repeat("\u0301", 50000) + strings.Repeat("b", 300)
}

func within(t *testing.T, limit time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("took longer than %v", limit)
	}
}

func TestHardWrapIsLinearOnLongZeroWidthRuns(t *testing.T) {
	within(t, 3*time.Second, func() {
		for _, l := range hardWrap(hostileText(), 20) {
			if lipgloss.Width(l) > 20 {
				t.Errorf("line %d wide", lipgloss.Width(l))
			}
		}
	})
}

func TestWrapTextIsLinearOnLongZeroWidthRuns(t *testing.T) {
	within(t, 3*time.Second, func() {
		for _, l := range wrapText(hostileText(), 20) {
			if lipgloss.Width(l) > 20 {
				t.Errorf("line %d wide", lipgloss.Width(l))
			}
		}
	})
}

func TestWrapTextIsLinearOnLongPlainWords(t *testing.T) {
	within(t, 3*time.Second, func() {
		if n := len(wrapText(strings.Repeat("x", 200000), 10)); n != 20000 {
			t.Errorf("%d lines, want 20000", n)
		}
	})
}

func TestHardWrapKeepsMarksWithTheirLetter(t *testing.T) {
	got := hardWrap("e\u0301e\u0301e\u0301", 2)
	if strings.Join(got, "|") != "e\u0301e\u0301|e\u0301" {
		t.Errorf("got %q", got)
	}
}
