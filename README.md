# grepx

Search one file or Go reader at a time. Package `grep` uses the standard
library and targets Go 1.13.12. No cgo or subprocess is needed at runtime.

## Example

```go
package main

import (
    "context"
    "fmt"
    "log"
    "os"

    "github.com/caozhuozi/grepx"
)

func main() {
    s, err := grep.Compile("loss=", grep.Options{
        Fixed: true, MaxMatches: 10, Before: 1, After: 1,
    })
    if err != nil { log.Fatal(err) }
    n, err := s.File(context.Background(), "train.log", func(e grep.Event) error {
        sep := ":"
        if e.Context { sep = "-" }
        _, err := fmt.Fprintf(os.Stdout, "%d%s%s\n", e.Line, sep, e.Text)
        return err
    })
    if err != nil { log.Fatal(err) }
    fmt.Fprintln(os.Stderr, n, "selected lines")
}
```

Use `s.Search(ctx, reader, callback)` for a stream. See
[the executable example](grep_test.go). File closes its file even on callback
failure. Search leaves the reader open. Share a compiled searcher across
goroutines with separate readers. Callbacks run synchronously in input order.
To collect results, append events to your own slice. Their strings remain valid.

## Search modes

Set `Options.Mode` when compiling a searcher. Existing callers get `grep.Auto`.

| Mode | Behavior |
|---|---|
| `grep.Auto` | Use block skipping for eligible unlimited searches. Stay line by line when MaxMatches is positive. |
| `grep.Line` | Check each line. Useful for early hits and dense matches. |
| `grep.Block` | Try block skipping even with a limit, for example when the first hit is far into a log. |

```go
s, err := grep.Compile("ERROR", grep.Options{
    Mode: grep.Block, Fixed: true, MaxMatches: 10,
})
```

Block skipping supports nonempty case-sensitive fixed strings and
case-insensitive ASCII fixed strings, including in mixed UTF-8 text. It skips complete nonmatching lines in one step, counts their LFs,
and leaves the candidate line and incomplete suffix to the line reader.
It never waits for a whole block. The same line reader handles long lines,
CRLF, fragments and callbacks in every mode.

Regexps, Word, non-ASCII case-insensitive patterns, Invert and required leading context use line
scanning. Trailing context is read line by line. Count-only searches need
no context. A buffer larger than MaxLineBytes is checked line by line
until skipping is safe. Block is an optimization hint. Dense hits can
make the extra search more expensive than Line.

## Semantics

- Compile checks Go regexp syntax. Fixed quotes metacharacters and uses byte
  search for nonempty case-sensitive literals without Word. IgnoreCase uses
  Go regexp Unicode simple folding, without normalization or multi-character
  expansions. Word wraps the whole expression in ASCII word boundaries
  (word characters are A-Z, a-z, 0-9 and underscore). This does not segment Chinese.
- Lines start at 1. LF and CRLF are stripped. A final unterminated line is
  searched, a lone CR is data, and a terminal LF adds no extra line.
  Invert selects nonmatching lines.
- MaxMatches limits selected **lines**. Zero is unlimited. Before and After
  produce full context lines once, even across overlapping windows. A selected
  line takes precedence until the cap. After that, at most After further lines
  are emitted as context, even if they match. No later lines are scanned.
  Buffered reads may advance the underlying reader beyond the last event.
- OnlyMatching emits every nonempty nonoverlapping fragment in the original
  spelling, including all fragments on the last selected line. Zero-width
  hits and inverted selections still count but have no fragments.
  CountOnly or a nil callback skips all output and context, stopping at the cap.
- Negative limits are invalid. MaxLineBytes defaults to 8 MiB of content.
  Oversized lines return ErrLineTooLong. Errors from reads and callbacks
  stop the search. The partial count includes selections made before callback
  failure. Cancellation is cooperative between lines, long-line blocks and
  events. It cannot interrupt a blocked read, regexp call or callback.
- Memory includes a 16 KiB read buffer, long-line scratch space and up to
  Before pending lines. Regexp fragment mode additionally stores match
  indices for one line, which can be costly for dense patterns. Bound line
  length and context for untrusted input. Retained output is caller-owned.
  No multiline matching, traversal, parallel file scheduling or ignore rules.

## Reference notes

Reviewed [sift at 76db109](https://github.com/svent/sift/tree/76db109f2aeac08d9ca1d29999dd1a6272f7051c)
by source inspection. The snapshot contained no test suite. In matching.go,
sift aligns blocks to newlines, filters duplicate line hits and can read
context from the file again. Here a forward-only ring also works on pipes.
options.go and output.go map --only-matching to replacement output.
In this revision -o selects an output destination, -m enables multiline,
and literal and limit are -Q/--literal and --limit. We expose options directly
and deliberately report multiple fragments per line. We group alternatives
for Word and use regexp folding instead of lowercasing input bytes
(see matching_other.go). These are independent tests, not CLI parity claims.

[ripgrep at 496a9db](https://github.com/BurntSushi/ripgrep/tree/496a9db8afade4e21334133af92fabff15f7cf4e/crates)
separates Matcher (matcher/src/lib.rs) from Sink (searcher/src/sink.rs).
Here selection is separate from event delivery through a single callback.
No third-party source is included.

## Verification and benchmarks

Run with the Go 1.13.12 toolchain on Linux amd64.

```sh
export CGO_ENABLED=0
go version
GREPX_LARGE=1 go test -cover ./...
go vet ./...
GOARCH=arm64 go test -c -o /tmp/grepx-arm64.test
go test -run '^$' -bench BenchmarkFile -benchmem
GREPX_RG=1 GREPX_SIFT=1 go test -run '^$' -bench BenchmarkFile -benchmem -benchtime=150ms -count=5
```

GREPX_LARGE scans a synthetic 3 GiB stream. Set either CLI variable independently
to include just that tool. Each enabled executable must be on PATH.

### End-to-end latency per search

This benchmark models a Go service handling repeated file searches.

- **grepx/in-process** reuses a compiled matcher. Each request opens and closes
  the file and checks the line number and text in a Go callback.
- **rg/subprocess** and **sift/subprocess** each launch a fresh executable from
  Go via `exec.Command(...).Output()` per request. Timing includes process
  startup, CLI initialization, search, output formatting, stdout capture,
  waiting for exit and checking the result. Executable lookup is outside
  the timer. Go allocation metrics exclude the child processes.

All three use the same warm temporary file per size (seed 42), with exactly
one literal hit on line 1. max1 requests one selected line. max0 scans to EOF.
Every iteration checks line 1 and the text "hit". CLI equivalents follow.

```sh
rg --no-config -n -F -m 1 hit FILE
sift --no-conf --no-color --no-filename -n -Q --limit 1 hit FILE
# For max0 omit "-m 1" or "--limit 1".
```

Sample medians of five runs (150 ms benchmark target), Linux amd64,
Go 1.13.12 driver and grepx, ripgrep 15.2.0, sift 76db109 built with Go 1.23.12.

| Rows | Limit | Auto | Line | Block | rg (subprocess) | sift (subprocess) |
|---:|---:|---:|---:|---:|---:|---:|
| 64 | 1 | 11.8 µs | 15.1 µs | 19.6 µs | 11.74 ms | 22.17 ms |
| 64 | Unlimited | 20.5 µs | 21.4 µs | 21.6 µs | 10.82 ms | 40.13 ms |
| 100000 | 1 | 25.2 µs | 27.7 µs | 17.8 µs | 5.04 ms | 51.30 ms |
| 100000 | Unlimited | 2.10 ms | 7.19 ms | 1.67 ms | 8.44 ms | 13.57 ms |

These results compare integration choices. They do not isolate matcher speed
or process startup cost. Scheduling, file cache and hit position affect timing.
Repeat on the target host before projecting service latency.

### Fixed strings with IgnoreCase

For a nonempty ASCII literal with Fixed and IgnoreCase enabled and Word
disabled, Compile builds a KMP prefix table once. The scanner folds ASCII
bytes during comparison without allocating a lowercased line. At startup,
the package derives non-ASCII equivalents of ASCII characters from
Go's unicode.SimpleFold cycles. For example, "disk" matches "DIſK".
Other non-ASCII characters break partial matches without triggering a
regexp rescan. OnlyMatching reports the original spelling and byte span.
Non-ASCII patterns, empty patterns and Word still use regexp.

BenchmarkMixedJSONL compares 65,536 equal-length JSONL records with
"sample" or "样本" near the start of each record. The query "disk" has
64 mixed-case hits. Run with Go 1.13.12:

```sh
go test -run '^$' -bench MixedJSONL -benchtime=3x -count=5 -cpu=1
```

Median elapsed times on a shared Linux amd64 host, alternating the
baseline (3f97b16 plus the benchmark) and the optimized build:

| Label | Mode | Baseline | Optimized |
|---|---|---:|---:|
| ASCII | Line | 27.95 ms | 13.92 ms |
| ASCII | Block | 27.16 ms | 8.28 ms |
| Chinese | Line | 156.43 ms | 15.27 ms |
| Chinese | Block | 165.19 ms | 11.77 ms |

### Workload benchmarks

```sh
go test -run '^$' -bench 'Benchmark(IgnoreCase|Text)$' -benchtime=200ms -benchmem -count=5
GREPX_GIB=1 go test -run '^$' -bench '^BenchmarkFile1GiB$' -benchtime=1x -benchmem -count=3
```

BenchmarkIgnoreCase compares a compiled fixed matcher against the equivalent
quoted case-insensitive regexp on identical input. BenchmarkText scans
Chinese text, JSONL and a 4 MiB JSON line. Both use in-memory readers and
verify counts. Use -benchmem to track scratch allocations for long lines.

BenchmarkFile1GiB needs more than 1 GiB free in TMPDIR. Choose a disk-backed
directory if the system temporary directory is a RAM filesystem. The benchmark
writes every byte, syncs, closes and verifies a 1,073,741,824-byte file before
timing. Each iteration reopens it and verifies 1024 selected lines, one per
MiB, among 256-byte records. Cleanup is outside the timer. The median full
scan took 291 ms (3693 MB/s, 5 allocations) with a warm page cache.
This does not measure cold disk bandwidth.

## License

[MIT](LICENSE) © 2026 caozhuozi
