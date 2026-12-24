package grep_test

import (
	"context"
	"io/ioutil"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/caozhuozi/grepx"
)

// compare the fixed matcher with its previous quoted regexp path.
func BenchmarkIgnoreCase(b *testing.B) {
	for _, tc := range []struct {
		name, pattern, row string
		hits               int64
	}{
		{"ASCII-miss", "error", "step=199 loss=0.45 status=ok\n", 0},
		{"ASCII-hit", "error", "step=199 loss=0.45 status=ErRoR\n", 1},
		{"ASCII-repeated", "aaaaab", strings.Repeat("A", 250) + "B\n", 1},
		{"Unicode-fold", "disk", "status=DIſK\n", 1},
	} {
		input := strings.Repeat(tc.row, 4096)
		b.Run(tc.name+"/fixed", func(b *testing.B) {
			benchText(b, input, tc.pattern, grep.Options{Fixed: true, IgnoreCase: true}, tc.hits*4096)
		})
		b.Run(tc.name+"/regexp", func(b *testing.B) {
			benchText(b, input, regexp.QuoteMeta(tc.pattern), grep.Options{IgnoreCase: true}, tc.hits*4096)
		})
	}
}

func benchText(b *testing.B, input, pattern string, o grep.Options, want int64) {
	s := must(b, pattern, o)
	b.ReportAllocs()
	b.SetBytes(int64(len(input)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n, err := s.Search(context.Background(), strings.NewReader(input), nil)
		if err != nil || n != want {
			b.Fatalf("got %d, %v, want %d", n, err, want)
		}
	}
}

func BenchmarkText(b *testing.B) {
	b.Run("Chinese", func(b *testing.B) {
		input := strings.Repeat("训练正常\n训练失败，请检查输入\n", 16384)
		benchText(b, input, "失败", grep.Options{Fixed: true}, 16384)
	})
	b.Run("JSONL", func(b *testing.B) {
		input := strings.Repeat("{\"step\":42,\"status\":\"ok\"}\n", 32768) + "{\"step\":43,\"status\":\"ERROR\"}\n"
		benchText(b, input, "error", grep.Options{Fixed: true, IgnoreCase: true}, 1)
	})
	b.Run("JSONL-4MiB-line", func(b *testing.B) {
		const prefix = "{\"message\":\""
		const suffix = "ERROR\"}"
		input := prefix + strings.Repeat("x", (4<<20)-len(prefix)-len(suffix)) + suffix + "\n"
		benchText(b, input, "ERROR", grep.Options{Fixed: true}, 1)
	})
}

func BenchmarkFile1GiB(b *testing.B) {
	if os.Getenv("GREPX_GIB") != "1" {
		b.Skip("set GREPX_GIB=1 with at least 1 GiB free in TMPDIR")
	}
	b.StopTimer()
	f, err := ioutil.TempFile("", "grepx-gib-")
	if err != nil {
		b.Fatal(err)
	}
	defer os.Remove(f.Name())
	const size int64 = 1 << 30
	const blockSize = 1 << 20
	// Write every byte, with one marker at the end of each MiB.
	block := []byte(strings.Repeat(strings.Repeat("x", 255)+"\n", blockSize/256))
	copy(block[len(block)-4:], "hit")
	for written := int64(0); written < size; written += blockSize {
		if _, err = f.Write(block); err != nil {
			f.Close()
			b.Fatal(err)
		}
	}
	if err = f.Sync(); err != nil {
		f.Close()
		b.Fatal(err)
	}
	if err = f.Close(); err != nil {
		b.Fatal(err)
	}
	info, err := os.Stat(f.Name())
	if err != nil {
		b.Fatal(err)
	}
	if info.Size() != size {
		b.Fatalf("file size %d, want %d", info.Size(), size)
	}
	s := must(b, "hit", grep.Options{Fixed: true, CountOnly: true})
	b.SetBytes(size)
	b.ReportAllocs()
	b.ResetTimer()
	b.StartTimer()
	for i := 0; i < b.N; i++ {
		n, err := s.File(context.Background(), f.Name(), nil)
		if err != nil || n != size/blockSize {
			b.Fatalf("got %d, %v", n, err)
		}
	}
	b.StopTimer()
}

// BenchmarkMixedJSONL keeps the byte size, hit positions and query identical.
func BenchmarkMixedJSONL(b *testing.B) {
	for _, sample := range []struct{ name, label string }{{"ASCII", "sample"}, {"Chinese", "样本"}} {
		row := "{\"label\":\"" + sample.label + "\",\"message\":\"step=100 loss=0.42 status=okay\"}\n"
		batch := strings.Repeat(row, 1023) + strings.Replace(row, "okay", "DiSk", 1)
		input := strings.Repeat(batch, 64)
		for _, mode := range []struct {
			name string
			mode grep.Mode
		}{{"Line", grep.Line}, {"Block", grep.Block}} {
			b.Run(sample.name+"/"+mode.name, func(b *testing.B) {
				benchText(b, input, "disk", grep.Options{Fixed: true, IgnoreCase: true, Mode: mode.mode}, 64)
			})
		}
	}
}
