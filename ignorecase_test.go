package grep_test

import (
	"context"
	"math/rand"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/caozhuozi/grepx"
)

func TestFixedIgnoreCase(t *testing.T) {
	rows := []string{"", "DIſK disk DISK diSK", "x.K x.k x.K", "中文错误Éé", "AaAaaB", "AaAaA", "SſsKkK", "[a] [A] [B]", "@ ` [ {", "Straße STRASSE", "\xffK", "Σσς", strings.Repeat("a", 16383) + "bC"}
	rng := rand.New(rand.NewSource(42))
	alphabet := []rune("aAbBcCkKsSKſ中Éé.[]")
	for i := 0; i < 100; i++ {
		runes := make([]rune, rng.Intn(80))
		for j := range runes {
			runes[j] = alphabet[rng.Intn(len(alphabet))]
		}
		rows = append(rows, string(runes))
	}
	input := strings.Join(rows, "\r\n")
	for _, p := range []string{"disk", "x.k", "é", "aa", "aaaab", "abc", "[A]", "s", "k", "sk", "SS", "σ", "@", "[", ""} {
		ref := regexp.MustCompile("(?i)" + regexp.QuoteMeta(p))
		for _, word := range []bool{false, true} {
			if word {
				ref = regexp.MustCompile("(?i)\\b(?:" + regexp.QuoteMeta(p) + ")\\b")
			}
			var want []grep.Event
			var lines int64
			for i, row := range rows {
				if ref.MatchString(row) {
					lines++
				}
				for _, hit := range ref.FindAllString(row, -1) {
					if hit != "" {
						want = append(want, grep.Event{Line: int64(i + 1), Text: hit})
					}
				}
			}
			s := must(t, p, grep.Options{Fixed: true, IgnoreCase: true, Word: word, OnlyMatching: true})
			var got []grep.Event
			n, err := s.Search(context.Background(), strings.NewReader(input), func(e grep.Event) error { got = append(got, e); return nil })
			if err != nil || n != lines || !reflect.DeepEqual(got, want) {
				t.Fatalf("pattern %q word=%v: %d lines, %d events, %v; want %d lines, %d events", p, word, n, len(got), err, lines, len(want))
			}
		}
	}
}

func TestMixedFoldBlocks(t *testing.T) {
	// Split a Kelvin sign across the default read boundary.
	prefix := "start\n" + strings.Repeat("x", 16383-len("start\n")-4)
	input := prefix + "DIſK\r\n" + strings.Repeat("中文 di中sk\n", 3000) + "中DiſKdisk\n后文\nDISK"
	want := []grep.Event{{Line: 2, Text: "DIſK"}, {Line: 3, Text: "中文 di中sk", Context: true}, {Line: 3003, Text: "DiſK"}, {Line: 3003, Text: "disk"}, {Line: 3004, Text: "后文", Context: true}}
	for _, mode := range []grep.Mode{grep.Line, grep.Block, grep.Auto} {
		s := must(t, "disk", grep.Options{Mode: mode, Fixed: true, IgnoreCase: true, OnlyMatching: true, MaxMatches: 2, After: 1})
		var got []grep.Event
		n, err := s.Search(context.Background(), strings.NewReader(input), func(e grep.Event) error {
			got = append(got, e)
			return nil
		})
		if err != nil || n != 2 || !reflect.DeepEqual(got, want) {
			t.Fatalf("mode %v: %d %v %v", mode, n, err, got)
		}
	}
}
