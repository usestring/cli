package main

import "testing"

func TestAnOutlineShowsHeadingsAsTerminalText(t *testing.T) {
	page := "# Title\x1b]52;c;dGV4dA==\x07\n## Next\u202e step\r\n"
	if got, want := outline(page), "1 # Title]52;c;dGV4dA== · 2 ## Next step"; got != want {
		t.Fatalf("outline = %q, want %q", got, want)
	}
}
