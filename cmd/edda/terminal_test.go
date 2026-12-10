package main

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestPresentationFlagPreservesValuesAndTerminator(t *testing.T) {
	for _, tc := range []struct {
		input, want []string
		disabled    bool
	}{
		{[]string{"--no-color", "status", "--offline"}, []string{"status", "--offline"}, true},
		{[]string{"status", "--offline", "--no-color"}, []string{"status", "--offline"}, true},
		{[]string{"create", "--title", "--no-color"}, []string{"create", "--title", "--no-color"}, false},
		{[]string{"rm", "--", "--no-color"}, []string{"rm", "--", "--no-color"}, false},
	} {
		got, disabled := presentationArgs(tc.input)
		if !reflect.DeepEqual(got, tc.want) || disabled != tc.disabled {
			t.Fatal(tc.input, got, disabled)
		}
	}
}
func TestPlainHelpIsCompactAndNoColorFlagWorks(t *testing.T) {
	var out, diagnostic bytes.Buffer
	if err := run([]string{"--no-color"}, &out, &diagnostic); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(out.String(), "\x1b\r") || strings.Count(out.String(), "\n") > 20 {
		t.Fatalf("noisy help: %s", &out)
	}
	if !strings.Contains(out.String(), "edda status") || !strings.Contains(out.String(), "help commands") {
		t.Fatal(out.String())
	}
	if diagnostic.Len() != 0 {
		t.Fatal("help wrote diagnostics")
	}
}
func TestProgressTruncationKeepsOneLine(t *testing.T) {
	for _, width := range []int{20, 40, 80} {
		text := shortProgress(strings.Repeat("文", 100), width)
		cells := 0
		for _, r := range text {
			cells++
			if r > 127 {
				cells++
			}
		}
		if cells > width-2 || !strings.HasSuffix(text, "...") {
			t.Fatal(width, cells, text)
		}
	}
}
