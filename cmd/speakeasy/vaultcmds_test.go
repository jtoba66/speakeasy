package main

import (
	"strings"
	"testing"
)

// vault import -backup - reads the key from stdin, with or without a newline.
func TestReadLine(t *testing.T) {
	for in, want := range map[string]string{"key\n": "key", "key": "key", " key \r\nmore\n": "key"} {
		if got, err := readLine(strings.NewReader(in)); err != nil || got != want {
			t.Errorf("readLine(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := readLine(strings.NewReader("")); err == nil {
		t.Error("empty stdin accepted")
	}
}
