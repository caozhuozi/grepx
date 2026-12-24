// Package grep searches individual text streams by line.
package grep

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"unicode"
	"unicode/utf8"
)

// ErrLineTooLong indicates that a line exceeded MaxLineBytes.
var ErrLineTooLong = errors.New("grep: line too long")

// Mode chooses how to find candidate lines. Selection semantics never change.
type Mode uint8

const (
	// Auto enables block skipping for eligible unlimited searches.
	Auto Mode = iota
	// Line checks every line individually.
	Line
	// Block also tries block skipping on limited searches. Ineligible
	// searches and partial lines use the line scanner.
	Block
)

// Options controls line selection and delivery. Zero values select regexp mode.
type Options struct {
	Mode                            Mode
	Fixed, IgnoreCase, Word, Invert bool
	CountOnly, OnlyMatching         bool
	Before, After                   int
	MaxMatches                      int64 // Selected lines, zero means unlimited.
	MaxLineBytes                    int   // Excludes LF or CRLF. Zero selects 8 MiB.
}

// Event holds a full line or one matching fragment. Text may be retained.
type Event struct {
	Line    int64 // One-based.
	Text    string
	Context bool
}

// Searcher is immutable and safe for concurrent searches.
type Searcher struct {
	opt     Options
	literal []byte
	re      *regexp.Regexp
	fold    *asciiPattern
}

// Compile validates options and prepares a reusable matcher.
func Compile(pattern string, o Options) (*Searcher, error) {
	if o.Mode > Block {
		return nil, errors.New("grep: invalid search mode")
	}
	if o.Before < 0 || o.After < 0 || o.MaxMatches < 0 || o.MaxLineBytes < 0 {
		return nil, errors.New("grep: negative limit or context")
	}
	if o.MaxLineBytes == 0 {
		o.MaxLineBytes = 8 << 20
	}
	if o.CountOnly {
		o.Before, o.After = 0, 0
	}
	s := &Searcher{opt: o}
	if o.Fixed {
		if !o.Word && !o.IgnoreCase && pattern != "" {
			s.literal = []byte(pattern)
			return s, nil
		}
		if o.IgnoreCase && !o.Word && pattern != "" {
			s.fold = compileASCII(pattern)
			if s.fold != nil {
				return s, nil
			}
		}
		pattern = regexp.QuoteMeta(pattern)
	}
	// Validate before wrapping so unmatched parentheses cannot escape the group.
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	if o.Word {
		pattern = "\\b(?:" + pattern + ")\\b"
	}
	if o.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	if o.Word || o.IgnoreCase {
		re, err = regexp.Compile(pattern)
		if err != nil {
			return nil, err
		}
	}
	s.re = re
	return s, nil
}

// asciiPattern uses KMP to bound work on repetitive inputs without
// allocating a lowercase copy of each line.
type asciiPattern struct {
	lower  []byte
	prefix []int
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func compileASCII(pattern string) *asciiPattern {
	for i := 0; i < len(pattern); i++ {
		if pattern[i] >= 128 {
			return nil
		}
	}
	a := &asciiPattern{lower: []byte(pattern), prefix: make([]int, len(pattern))}
	for i, c := range a.lower {
		a.lower[i] = lowerASCII(c)
		if i > 0 {
			a.prefix[i] = a.advance(a.prefix[i-1], a.lower[i])
		}
	}
	return a
}

func (a *asciiPattern) advance(j int, c byte) int {
	for j > 0 && a.lower[j] != c {
		j = a.prefix[j-1]
	}
	if a.lower[j] == c {
		return j + 1
	}
	return 0
}

// Enumerate the Go toolchain's simple-fold cycles once. Only UTF-8
// sequences in these cycles can participate in an ASCII literal match.
type foldAlias struct {
	encoded []byte
	lower   byte
}

var asciiAliases = func() [256][]foldAlias {
	var table [256][]foldAlias
	for c := rune(0); c < utf8.RuneSelf; c++ {
		if 'A' <= c && c <= 'Z' {
			continue
		}
		for r := unicode.SimpleFold(c); r != c; r = unicode.SimpleFold(r) {
			if r < utf8.RuneSelf {
				continue
			}
			enc := []byte(string(r))
			table[enc[0]] = append(table[enc[0]], foldAlias{enc, byte(c)})
		}
	}
	return table
}()

// find returns byte offsets in the original input. Ordinary non-ASCII
// bytes break a partial match. Never join ASCII runs across them.
func (a *asciiPattern) find(p []byte) (int, int) {
	j, lastWide := 0, 0
	for i := 0; i < len(p); {
		c := p[i]
		if c < utf8.RuneSelf {
			c = lowerASCII(c)
			i++
		} else {
			for _, alias := range asciiAliases[c] {
				if bytes.HasPrefix(p[i:], alias.encoded) {
					c = alias.lower
					i += len(alias.encoded)
					lastWide = i
					break
				}
			}
			if c >= utf8.RuneSelf {
				j = 0
				i++
				continue
			}
		}
		if j == 0 && c != a.lower[0] {
			continue
		}
		j = a.advance(j, c)
		if j == len(a.lower) {
			start := i - j
			// Only a hit containing a multibyte equivalent needs a
			// rune walk. KMP prefix lengths count symbols, not bytes.
			if lastWide > start {
				start = i
				for k := 0; k < j; k++ {
					_, width := utf8.DecodeLastRune(p[:start])
					start -= width
				}
			}
			return start, i
		}
	}
	return -1, -1
}

func (s *Searcher) matches(p []byte) bool {
	if s.fold != nil {
		i, _ := s.fold.find(p)
		return i >= 0
	}
	if s.re != nil {
		return s.re.Match(p)
	}
	return bytes.Contains(p, s.literal)
}

func (s *Searcher) emitMatch(n int64, p []byte, send func(Event) error) error {
	if !s.opt.OnlyMatching {
		return send(Event{Line: n, Text: string(p)})
	}
	if s.opt.Invert {
		return nil
	}
	if s.fold != nil {
		for {
			i, end := s.fold.find(p)
			if i < 0 {
				return nil
			}
			if err := send(Event{Line: n, Text: string(p[i:end])}); err != nil {
				return err
			}
			p = p[end:]
		}
	}
	if s.re != nil {
		for _, span := range s.re.FindAllIndex(p, -1) {
			if span[0] != span[1] {
				if err := send(Event{Line: n, Text: string(p[span[0]:span[1]])}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for {
		i := bytes.Index(p, s.literal)
		if i < 0 {
			return nil
		}
		if err := send(Event{Line: n, Text: string(s.literal)}); err != nil {
			return err
		}
		p = p[i+len(s.literal):]
	}
}

// File opens and closes path and otherwise behaves like Search.
func (s *Searcher) File(ctx context.Context, path string, fn func(Event) error) (count int64, err error) {
	if err = ctx.Err(); err != nil {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() {
		if e := f.Close(); err == nil {
			err = e
		}
	}()
	return s.Search(ctx, f, fn)
}

// Search returns selected lines counted so far, including a line whose
// callback failed. A nil callback requests a count. It never closes r.
func (s *Searcher) Search(ctx context.Context, r io.Reader, fn func(Event) error) (int64, error) {
	o := s.opt
	countOnly := o.CountOnly || fn == nil
	send := func(e Event) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(e); err != nil {
			return err
		}
		return ctx.Err()
	}
	br := bufio.NewReaderSize(r, 16<<10)
	// Only discard misses when they cannot be selected or needed as context.
	skip := (len(s.literal) > 0 || s.fold != nil) && !o.Invert && (countOnly || o.Before == 0) &&
		(o.Mode == Block || (o.Mode == Auto && o.MaxMatches == 0))
	var pending []Event
	var head, after int
	var count int64
	var scratch []byte
	for n := int64(1); ; n++ {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		if skip && after == 0 && br.Buffered() > 0 {
			n += s.skipMisses(br, o.MaxLineBytes)
		}
		p, err := readLine(ctx, br, &scratch, o.MaxLineBytes)
		if err == io.EOF {
			return count, ctx.Err()
		}
		if err != nil {
			return count, err
		}
		limited := o.MaxMatches > 0 && count >= o.MaxMatches
		if !limited && s.matches(p) != o.Invert {
			count++
			if !countOnly {
				// The ring contains only lines not already sent as trailing context.
				for i := range pending {
					j := (head + i) % len(pending)
					if err := send(pending[j]); err != nil {
						return count, err
					}
					pending[j] = Event{}
				}
				pending = pending[:0]
				head = 0
				if err := s.emitMatch(n, p, send); err != nil {
					return count, err
				}
				after = o.After
			}
		} else if after > 0 {
			if err := send(Event{n, string(p), true}); err != nil {
				return count, err
			}
			after--
		} else if !countOnly && o.Before > 0 {
			e := Event{n, string(p), true}
			if len(pending) < o.Before {
				pending = append(pending, e)
			} else {
				pending[head] = e
				head = (head + 1) % o.Before
			}
		}
		if o.MaxMatches > 0 && count >= o.MaxMatches && after == 0 {
			return count, ctx.Err()
		}
	}
}

// skipMisses searches only bytes already buffered, so a pipe never has to
// supply a full block. Keep the candidate line and any incomplete suffix:
// a literal may span two reads. readLine checks the candidate as usual.
func (s *Searcher) skipMisses(br *bufio.Reader, max int) int64 {
	size := br.Buffered()
	// A larger block could hide an oversized line. Let readLine validate it.
	if size > max {
		return 0
	}
	data, _ := br.Peek(size)
	prefix := data
	var hit int
	if s.fold != nil {
		hit, _ = s.fold.find(data)
	} else {
		hit = bytes.Index(data, s.literal)
	}
	if hit >= 0 {
		prefix = data[:hit]
	}
	end := bytes.LastIndexByte(prefix, '\n') + 1
	if end == 0 {
		return 0
	}
	lines := bytes.Count(prefix[:end], []byte{'\n'})
	// end never exceeds Buffered, so Discard cannot read or fail.
	br.Discard(end)
	return int64(lines)
}

// Borrow short lines directly from br. Allow a CR to straddle the buffer edge.
func readLine(ctx context.Context, br *bufio.Reader, scratch *[]byte, max int) ([]byte, error) {
	buf := (*scratch)[:0]
	for {
		part, err := br.ReadSlice('\n')
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		switch err {
		case nil:
			part = part[:len(part)-1]
		case io.EOF:
			if len(part) == 0 && len(buf) == 0 {
				return nil, io.EOF
			}
		case bufio.ErrBufferFull:
		default:
			return nil, err
		}
		if err == bufio.ErrBufferFull || len(buf) > 0 {
			buf = append(buf, part...)
			*scratch = buf
			if err == bufio.ErrBufferFull {
				if len(buf) > max && !(len(buf)-1 == max && buf[max] == '\r') {
					return nil, ErrLineTooLong
				}
				continue
			}
			part = buf
		}
		if err == nil {
			part = bytes.TrimSuffix(part, []byte{'\r'})
		}
		if len(part) > max {
			return nil, ErrLineTooLong
		}
		return part, nil
	}
}
