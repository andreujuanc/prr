package git

import (
	"fmt"
	"strconv"
	"strings"
)

// DiffLine is one line of a unified diff, located on the new (head,
// RIGHT) side of the file.
type DiffLine struct {
	Text string // the raw diff line, +/-/space marker included
	// Kind is the hunk-body marker: '+', '-', ' ' or '\\' ("\ No
	// newline at end of file"); 0 for file and hunk headers.
	Kind byte
	New  int // new-side line number for '+' and ' ' lines, else 0
	Hunk int // 1-based hunk index within the diff, 0 outside hunks
}

// ParseDiffLines walks a unified diff (one file or several
// concatenated) and numbers every hunk line on the new side. Hunk
// bodies are delimited by the counts in their "@@" header, so an added
// line that itself starts with "++" or "@@" is not mistaken for a
// header. Malformed hunk headers leave the following lines unnumbered.
func ParseDiffLines(diff string) []DiffLine {
	var out []DiffLine
	hunk, oldLeft, newLeft, next := 0, 0, 0, 0
	for _, l := range strings.Split(strings.TrimSuffix(diff, "\n"), "\n") {
		dl := DiffLine{Text: l}
		inHunk := oldLeft > 0 || newLeft > 0
		switch {
		case inHunk && l != "" && (l[0] == '+' || l[0] == '-' || l[0] == ' '):
			dl.Kind, dl.Hunk = l[0], hunk
			if l[0] != '-' {
				dl.New = next
				next++
				newLeft--
			}
			if l[0] != '+' {
				oldLeft--
			}
		case inHunk && l == "":
			// Some tools strip the single space of an empty context line.
			dl.Kind, dl.Hunk, dl.New = ' ', hunk, next
			next++
			newLeft--
			oldLeft--
		case strings.HasPrefix(l, `\`) && hunk > 0:
			dl.Kind, dl.Hunk = '\\', hunk
		case strings.HasPrefix(l, "diff --git "):
			oldLeft, newLeft = 0, 0
		case strings.HasPrefix(l, "@@ "):
			o, n, start, ok := parseHunkCounts(l)
			if ok {
				hunk++
				oldLeft, newLeft, next = o, n, start
			} else {
				oldLeft, newLeft = 0, 0
			}
		}
		out = append(out, dl)
	}
	return out
}

// parseHunkCounts reads "@@ -a[,b] +c[,d] @@": the old and new line
// counts and the new-side start line.
func parseHunkCounts(header string) (oldCount, newCount, newStart int, ok bool) {
	fields := strings.Fields(header)
	if len(fields) < 3 || !strings.HasPrefix(fields[1], "-") || !strings.HasPrefix(fields[2], "+") {
		return 0, 0, 0, false
	}
	span := func(s string) (start, count int, ok bool) {
		a, b, hasCount := strings.Cut(s, ",")
		start, err := strconv.Atoi(a)
		if err != nil {
			return 0, 0, false
		}
		count = 1
		if hasCount {
			if count, err = strconv.Atoi(b); err != nil {
				return 0, 0, false
			}
		}
		return start, count, true
	}
	_, oldCount, ok1 := span(fields[1][1:])
	newStart, newCount, ok2 := span(fields[2][1:])
	return oldCount, newCount, newStart, ok1 && ok2
}

// NumberDiffLines returns diff with every hunk line prefixed by its
// line number in the new version of the file, e.g. " 42: +code";
// removed lines get a blank gutter of the same width. File and hunk
// headers are left as they are. Models cite these numbers instead of
// counting from the "@@" headers, which they get wrong by a few lines.
func NumberDiffLines(diff string) string {
	lines := ParseDiffLines(diff)
	width := 1
	for _, l := range lines {
		width = max(width, len(strconv.Itoa(l.New)))
	}
	var b strings.Builder
	b.Grow(len(diff) + len(lines)*(width+2))
	for _, l := range lines {
		switch {
		case l.New > 0:
			fmt.Fprintf(&b, "%*d: %s\n", width, l.New, l.Text)
		case l.Kind != 0:
			fmt.Fprintf(&b, "%*s  %s\n", width, "", l.Text)
		default:
			b.WriteString(l.Text + "\n")
		}
	}
	out := b.String()
	if !strings.HasSuffix(diff, "\n") {
		out = strings.TrimSuffix(out, "\n")
	}
	return out
}
