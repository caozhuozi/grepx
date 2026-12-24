package grep_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	"math/rand"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/caozhuozi/grepx"
)

func ExampleSearcher_Search() {
	s, err := grep.Compile("loss=", grep.Options{Fixed: true, MaxMatches: 1, After: 1})
	if err != nil {
		panic(err)
	}
	n, err := s.Search(context.Background(), strings.NewReader("start\nloss=1\ndone"), func(e grep.Event) error {
		fmt.Println(e.Line, e.Text, e.Context)
		return nil
	})
	fmt.Println(n, err)
	// Output:
	// 2 loss=1 false
	// 3 done true
	// 1 <nil>
}

func must(t testing.TB, p string, o grep.Options) *grep.Searcher {
	t.Helper()
	s, err := grep.Compile(p, o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func TestSelection(t *testing.T) {
	type O = grep.Options
	type E = grep.Event
	for _, tc := range []struct {
		name, p, input string
		o              O
		n              int64
		want           []E
	}{
		{"empty", "^$", "", O{}, 0, nil},
		{"blank", "^$", "中\r\n\r\n\n", O{}, 2, []E{{2, "", false}, {3, "", false}}},
		{"literal", ".", "a\n中文.", O{Fixed: true}, 1, []E{{2, "中文.", false}}},
		{"fold", "é.", "É.éX", O{Fixed: true, IgnoreCase: true, OnlyMatching: true}, 1, []E{{1, "É.", false}}},
		{"word", "a|b", "ax\n_b\n中b中", O{Word: true}, 1, []E{{3, "中b中", false}}},
		{"invert", "x", "x\n\ny", O{Invert: true, MaxMatches: 1}, 1, []E{{2, "", false}}},
		{"overlap", "x", "0\n1\n2\nx\na\nb\nx\nx\nz", O{Before: 2, After: 1}, 3, []E{{2, "1", true}, {3, "2", true}, {4, "x", false}, {5, "a", true}, {6, "b", true}, {7, "x", false}, {8, "x", false}, {9, "z", true}}},
		{"limit", "[0-9]+", "p\n12 3\n4\n5", O{Before: 1, After: 1, MaxMatches: 1, OnlyMatching: true}, 1, []E{{1, "p", true}, {2, "12", false}, {2, "3", false}, {3, "4", true}}},
		{"fixed fragments", "xx", "xxxxx\nxx", O{Fixed: true, OnlyMatching: true, MaxMatches: 1}, 1, []E{{1, "xx", false}, {1, "xx", false}}},
		{"zero", "^", "a", O{OnlyMatching: true}, 1, nil},
		{"inverse fragments", "x", "a", O{OnlyMatching: true, Invert: true}, 1, nil},
		{"count", "x", "xx\nx", O{CountOnly: true, OnlyMatching: true, Before: 1, After: 1, MaxMatches: 1}, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []E
			n, err := must(t, tc.p, tc.o).Search(context.Background(), strings.NewReader(tc.input), func(e E) error { got = append(got, e); return nil })
			if err != nil || n != tc.n || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("%d %#v %v", n, got, err)
			}
		})
	}
}
func TestLines(t *testing.T) {
	for _, p := range []string{strings.Repeat("a", 16383), `{"msg":"` + strings.Repeat("a", 16375) + "中文" + strings.Repeat("b", 1<<20) + `"}`} {
		for _, end := range []string{"", "\n", "\r\n"} {
			for _, delta := range []int{0, -1} {
				needle := "a"
				if len(p) > 16383 {
					needle = "中文"
				}
				s := must(t, needle, grep.Options{Fixed: true, MaxLineBytes: len(p) + delta})
				var got string
				n, err := s.Search(context.Background(), strings.NewReader(p+end), func(e grep.Event) error { got = e.Text; return nil })
				if delta == 0 && (err != nil || n != 1 || got != p) || delta < 0 && err != grep.ErrLineTooLong {
					t.Fatalf("%d %q %d %v", len(p), end, n, err)
				}
			}
		}
	}
}

var stop = errors.New("stop")

type chunks []string

func (c *chunks) Read(p []byte) (int, error) {
	if len(*c) == 0 {
		return 0, stop
	}
	n := copy(p, (*c)[0])
	*c = (*c)[1:]
	return n, nil
}
func TestStop(t *testing.T) {
	if _, err := grep.Compile("[", grep.Options{}); err == nil {
		t.Fatal("accepted bad regexp")
	}
	if _, err := grep.Compile("", grep.Options{Before: -1}); err == nil {
		t.Fatal("accepted negative before")
	}
	for _, count := range []bool{true, false} {
		r := chunks{"中", "文\n", "后\n", "extra\n"}
		s := must(t, "中文", grep.Options{CountOnly: count, MaxMatches: 1, After: 1})
		n, err := s.Search(context.Background(), &r, func(grep.Event) error { return nil })
		if n != 1 || err != nil || count && len(r) != 2 || !count && len(r) != 1 {
			t.Fatal(n, err, r)
		}
	}
	s := must(t, ".", grep.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := chunks{"x\n"}
	if n, err := s.Search(ctx, &r, nil); n != 1 || err != stop {
		t.Fatal(n, err)
	}
	if _, err := s.Search(ctx, strings.NewReader("x"), func(grep.Event) error { return stop }); err != stop {
		t.Fatal(err)
	}
	if _, err := s.Search(ctx, strings.NewReader("x"), func(grep.Event) error { cancel(); return nil }); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := s.File(ctx, "missing", nil); err != context.Canceled {
		t.Fatal(err)
	}
}
func fixture(t testing.TB, rows int) string {
	t.Helper()
	f, err := ioutil.TempFile("", "grepx")
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewSource(42))
	var data strings.Builder
	data.WriteString("hit\n")
	for i := 1; i < rows; i++ {
		fmt.Fprintf(&data, "{\"step\":%d,\"value\":%d}\n", i, rng.Int63())
	}
	_, err = io.WriteString(f, data.String())
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		os.Remove(f.Name())
		t.Fatal(err, closeErr)
	}
	return f.Name()
}
func TestFile(t *testing.T) {
	path := fixture(t, 32)
	defer os.Remove(path)
	if n, err := must(t, "hit", grep.Options{}).File(context.Background(), path, nil); n != 1 || err != nil {
		t.Fatal(n, err)
	}
}
func BenchmarkFile(b *testing.B) {
	for _, rows := range []int{64, 100000} {
		path := fixture(b, rows)
		defer os.Remove(path)
		for _, limit := range []int64{1, 0} {
			name := fmt.Sprintf("rows%d/max%d/", rows, limit)
			for _, mode := range []struct {
				name string
				mode grep.Mode
			}{{"auto", grep.Auto}, {"line", grep.Line}, {"block", grep.Block}} {
				b.Run(name+"grepx/in-process/"+mode.name, func(b *testing.B) {
					s := must(b, "hit", grep.Options{Fixed: true, MaxMatches: limit, Mode: mode.mode})
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						n, err := s.File(context.Background(), path, func(e grep.Event) error {
							if e.Line != 1 || e.Text != "hit" {
								b.Fatal(e)
							}
							return nil
						})
						if err != nil || n != 1 {
							b.Fatal(n, err)
						}
					}
				})
			}
			for _, cli := range []struct {
				tool, enable, limitFlag string
				flags                   []string
			}{
				{"rg", "GREPX_RG", "-m", []string{"--no-config", "-n", "-F"}},
				{"sift", "GREPX_SIFT", "--limit", []string{"--no-conf", "--no-color", "--no-filename", "-n", "-Q"}},
			} {
				b.Run(name+cli.tool+"/subprocess", func(b *testing.B) {
					if os.Getenv(cli.enable) != "1" {
						b.Skip("set " + cli.enable + "=1")
					}
					exe, err := exec.LookPath(cli.tool)
					if err != nil {
						b.Fatal(err)
					}
					args := cli.flags
					if limit == 1 {
						args = append(args, cli.limitFlag, "1")
					}
					args = append(args, "hit", path)
					// Time a fresh process per request, including output capture and wait.
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						out, err := exec.Command(exe, args...).Output()
						if err != nil || string(out) != "1:hit\n" {
							b.Fatalf("%s: output %q, error %v", cli.tool, out, err)
						}
					}
				})
			}
		}
	}
}

// blockStream repeats one line without materializing the fixture on disk.
type blockStream []byte

func (b blockStream) Read(p []byte) (int, error) { return copy(p, b), nil }

func TestLargeStream(t *testing.T) {
	if os.Getenv("GREPX_LARGE") != "1" {
		t.Skip("optional 3 GiB scan")
	}
	const lines = 3 << 18
	block := blockStream(strings.Repeat("x", 4095) + "\n")
	s := must(t, "x", grep.Options{Fixed: true, CountOnly: true})
	n, err := s.Search(context.Background(), io.LimitReader(block, lines*4096), nil)
	if err != nil || n != lines {
		t.Fatal(n, err)
	}
}

func TestModes(t *testing.T) {
	if _, err := grep.Compile("x", grep.Options{Mode: 99}); err == nil {
		t.Fatal("accepted invalid mode")
	}
	// Place the first byte of the literal at the end of the first buffer.
	split := "a\n" + strings.Repeat("x", 16381) + "中文中文\r\nnext\n"
	input := split + strings.Repeat("miss\r\n\n", 6000) + "中文\n中文\nlast\n中文"
	for _, o := range []grep.Options{
		{Fixed: true}, {Fixed: true, MaxMatches: 1, After: 2}, {Fixed: true, After: 2, OnlyMatching: true},
		{Fixed: true, Before: 2, After: 1}, {Fixed: true, CountOnly: true, Before: 2},
		{Fixed: true, Invert: true, MaxMatches: 4}, {Fixed: true, MaxLineBytes: 50}, {},
	} {
		var want []grep.Event
		var total int64
		var failure error
		for _, mode := range []grep.Mode{grep.Line, grep.Block, grep.Auto} {
			o.Mode = mode
			var got []grep.Event
			n, err := must(t, "中文", o).Search(context.Background(), strings.NewReader(input), func(e grep.Event) error { got = append(got, e); return nil })
			if mode == grep.Line {
				want, total, failure = got, n, err
				continue
			}
			if n != total || err != failure || !reflect.DeepEqual(got, want) {
				t.Fatalf("%+v: count=%d error=%v events=%d, want %d %v %d", o, n, err, len(got), total, failure, len(want))
			}
		}
	}
}
func TestBlockStop(t *testing.T) {
	for _, mode := range []grep.Mode{grep.Auto, grep.Block} {
		s := must(t, "hit", grep.Options{Mode: mode, Fixed: true, MaxMatches: 1, After: 1})
		r := chunks{"a\nb\nhit\nlast\n", "untouched"}
		var events []grep.Event
		n, err := s.Search(context.Background(), &r, func(e grep.Event) error { events = append(events, e); return nil })
		if n != 1 || err != nil || len(r) != 1 || !reflect.DeepEqual(events, []grep.Event{{3, "hit", false}, {4, "last", true}}) {
			t.Fatal(n, err, r, events)
		}
	}
}

func TestBlockErrors(t *testing.T) {
	s := must(t, "hit", grep.Options{Mode: grep.Block, Fixed: true})
	r := chunks{"a\nb\nhit\nmiss\n"}
	if n, err := s.Search(context.Background(), &r, nil); n != 1 || err != stop {
		t.Fatal(n, err)
	}
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		n, err := s.Search(ctx, strings.NewReader("a\nb\nhit\nhit"), func(e grep.Event) error {
			if cancelled {
				cancel()
				return nil
			}
			return stop
		})
		cancel()
		if n != 1 || cancelled && err != context.Canceled || !cancelled && err != stop {
			t.Fatal(n, err)
		}
	}
}

func TestBlockBoundaries(t *testing.T) {
	for _, tc := range []struct {
		input, pattern string
		max            int
		line           int64
		err            error
	}{
		{"a\nmiss\nmiss\n", "hit", 0, 0, nil},
		{"a\nmiss\r\nhit", "hit", 0, 3, nil},
		{"a\nmiss\r\nhit\r\n", "\r", 0, 0, nil},
		{"a\nmiss\nhit\n", "s\nh", 0, 0, nil},
		{"a\ntoo long\nhit\n", "hit", 3, 0, grep.ErrLineTooLong},
		{"a\n" + strings.Repeat("x", 16382) + "hit\n", "hit", 0, 2, nil},
	} {
		s := must(t, tc.pattern, grep.Options{Mode: grep.Block, Fixed: true, MaxLineBytes: tc.max})
		var line int64
		n, err := s.Search(context.Background(), strings.NewReader(tc.input), func(e grep.Event) error { line = e.Line; return nil })
		if err != tc.err || line != tc.line || (n == 0) != (tc.line == 0) || n > 1 {
			t.Fatal(tc.pattern, n, line, err)
		}
	}
}
