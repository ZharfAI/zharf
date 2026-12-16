package cmd

import (
	"bytes"
	"strings"
	"testing"
)

func TestCopyUpdate(t *testing.T) {
	const limit = 4
	for _, tc := range []struct {
		name     string
		body     string
		declared int64
		wantErr  bool
	}{
		{"known size", "abc", 3, false},
		{"exact limit", "abcd", 4, false},
		{"stream at limit", "abcd", -1, false},
		{"declared over limit", "abcde", 5, true},
		{"stream over limit", "abcdef", -1, true},
		{"short", "abc", 4, true},
		{"long", "abcd", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dst bytes.Buffer
			src := strings.NewReader(tc.body)
			n, err := copyUpdate(&dst, src, tc.declared, limit)
			if (err != nil) != tc.wantErr {
				t.Fatalf("copyUpdate error = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.declared > limit && src.Len() != len(tc.body) {
				t.Fatal("read an over-budget response despite its announced size")
			}
			if n != int64(dst.Len()) || n > limit+1 {
				t.Fatalf("copied %d bytes, buffer has %d", n, dst.Len())
			}
			if !tc.wantErr && dst.String() != tc.body {
				t.Fatalf("got %q, want %q", dst.String(), tc.body)
			}
		})
	}
}
