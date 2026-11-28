package qr

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// samples cover every version, up to the exact capacity of the largest.
func samples() []string {
	out := []string{"A", "https://192.168.100.116:8444/pair#c=ABCD-EFGH-JKLM&f=" + strings.Repeat("0a", 32) + "&n=mediator.local%3A8444"}
	for _, n := range []int{14, 15, 26, 42, 62, 84, 106, 122, 152, 180, 213} {
		out = append(out, strings.Repeat("Mq7#é ", 40)[:n])
	}
	return out
}

func TestEncode(t *testing.T) {
	sizes := map[int]bool{}
	for i, text := range samples() {
		m, err := Encode(text)
		if err != nil {
			t.Fatalf("%d bytes: %v", len(text), err)
		}
		sizes[len(m)] = true
		if !m[0][0] || m[1][1] || !m[3][3] || !m[len(m)-1][0] {
			t.Fatal("a corner square is missing")
		}
		// For checking with an independent reader: see CONTRIBUTING notes.
		if dir := os.Getenv("QR_OUT"); dir != "" {
			var b strings.Builder
			for _, row := range m {
				for _, dark := range row {
					if dark {
						b.WriteByte('1')
					} else {
						b.WriteByte('0')
					}
				}
				b.WriteByte('\n')
			}
			os.WriteFile(filepath.Join(dir, fmt.Sprintf("%02d.qr", i)), []byte(b.String()), 0o600)
			os.WriteFile(filepath.Join(dir, fmt.Sprintf("%02d.txt", i)), []byte(text), 0o600)
		}
	}
	if len(sizes) < 8 {
		t.Fatalf("only %d sizes tried", len(sizes))
	}
	if _, err := Encode(strings.Repeat("x", 214)); err != ErrTooLong {
		t.Fatal("text that is too long was accepted")
	}
}
