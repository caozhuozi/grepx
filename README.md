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
GREPX_RG=1 go test -run '^$' -bench BenchmarkFile -benchmem -count 5
```

GREPX_LARGE scans a synthetic 3 GiB stream. Benchmarks generate temporary
64-line and 100,000-line files with seed 42 and a single first-line hit.
max1 stops early and max0 scans to EOF. Go reuses a compiled matcher and
opens the file each iteration. Optional rg timings include starting the process
and capturing numbered output. Allocation counters exclude child memory.
These are warm-file latency measurements, not cold-storage throughput.
