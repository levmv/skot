package tools

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	maxEditLocations = 5
	maxEditHintLines = 12
	maxEditHintBytes = 4096
)

// Only diagnose rejected edits. A whitespace match never authorizes a write.
func editMatchError(path string, file, needle []byte, count int) error {
	if count > 1 {
		lines := editMatchLines(file, needle, len(needle))
		return fmt.Errorf("old_text occurs %d times in %s (%s). Include more surrounding text to select one occurrence", count, path, editLocations(lines))
	}
	if len(bytes.Trim(needle, " \t\r\n")) != 0 {
		// Adjacent blocks share a newline. Advance past only the leading
		// separator so we also see overlapping candidates.
		lines := editMatchLines(editLineKey(file), editLineKey(needle), 1)
		if len(lines) == 1 {
			return editWhitespaceError(path, file, needle, lines[0])
		}
		if len(lines) > 1 {
			return fmt.Errorf("old_text not found in %s. Blocks starting at %s match except for whitespace. Include more context and use exact whitespace", path, editLocations(lines))
		}
	}
	return fmt.Errorf("old_text not found in %s. Reread the file and provide one exact occurrence", path)
}

func editMatchLines(text, needle []byte, advance int) []int {
	var lines []int
	line := 1
	skipped := bytes.Count(needle[:advance], []byte{'\n'})
	for len(lines) <= maxEditLocations {
		at := bytes.Index(text, needle)
		if at < 0 {
			break
		}
		line += bytes.Count(text[:at], []byte{'\n'})
		if len(lines) == 0 || lines[len(lines)-1] != line {
			lines = append(lines, line)
		}
		text = text[at+advance:]
		line += skipped
	}
	return lines
}

func editLocations(lines []int) string {
	if len(lines) == 1 {
		return "line " + strconv.Itoa(lines[0])
	}
	var locations []string
	for _, line := range lines[:min(len(lines), maxEditLocations)] {
		locations = append(locations, strconv.Itoa(line))
	}
	if len(lines) > maxEditLocations {
		locations = append(locations, "…")
	}
	return "lines " + strings.Join(locations, ", ")
}

// Frame each block with newlines so only whole lines can match. Preserve
// blank lines and all whitespace inside the text of each line.
func editLineKey(text []byte) []byte {
	key := make([]byte, 0, len(text)+2)
	key = append(key, '\n')
	for len(text) > 0 {
		line, _, rest := nextEditLine(text)
		key = append(key, bytes.Trim(line, " \t")...)
		key = append(key, '\n')
		text = rest
	}
	return key
}

func nextEditLine(text []byte) (line []byte, ending string, rest []byte) {
	line, rest, ok := bytes.Cut(text, []byte{'\n'})
	if !ok {
		return line, "EOF", nil
	}
	if clean, ok := bytes.CutSuffix(line, []byte{'\r'}); ok {
		return clean, "CRLF", rest
	}
	return line, "LF", rest
}

func editWhitespaceError(path string, file, needle []byte, start int) error {
	for i := 1; i < start; i++ {
		_, _, file = nextEditLine(file)
	}
	var hint strings.Builder
	fmt.Fprintf(&hint, "old_text not found in %s. A block starting at line %d matches except for whitespace.", path, start)
	block, n := file, start
	excerpt, first := file, start
	var notedIndent, notedTrailing, notedEnding bool
	for len(needle) > 0 {
		if !notedIndent && !notedTrailing && !notedEnding {
			excerpt, first = file, n
		}
		actual, ending, rest := nextEditLine(file)
		wanted, wantEnding, remaining := nextEditLine(needle)
		if !bytes.Equal(actual, wanted) {
			indent, trailing := editLineEdges(actual)
			wantIndent, wantTrailing := editLineEdges(wanted)
			if !notedIndent && !bytes.Equal(indent, wantIndent) {
				fmt.Fprintf(&hint, "\nLine %d indentation differs (file %s, old_text %s).", n, editSpacing(indent), editSpacing(wantIndent))
				notedIndent = true
			}
			if !notedTrailing && !bytes.Equal(trailing, wantTrailing) {
				fmt.Fprintf(&hint, "\nLine %d trailing whitespace differs (file %s, old_text %s).", n, editSpacing(trailing), editSpacing(wantTrailing))
				notedTrailing = true
			}
		}
		if !notedEnding && wantEnding != "EOF" && ending != wantEnding {
			fmt.Fprintf(&hint, "\nLine %d ends with %s instead of %s.", n, ending, wantEnding)
			notedEnding = true
		}
		file, needle = rest, remaining
		n++
	}
	// Show the whole block when it fits, otherwise start at the first difference.
	if n-start <= maxEditHintLines && len(block)-len(file) <= maxEditHintBytes {
		excerpt, first = block, start
	}
	hint.WriteString("\n\n")
	n = first
	var sourceBytes int
	for line := range bytes.Lines(excerpt[:len(excerpt)-len(file)]) {
		sourceBytes += len(line)
		if n-first >= maxEditHintLines || sourceBytes > maxEditHintBytes {
			fmt.Fprintf(&hint, "[output truncated, read from line %d]", n)
			break
		}
		fmt.Fprintf(&hint, "%6d\t%s", n, line)
		n++
	}
	return errors.New(hint.String())
}

func editLineEdges(line []byte) (indent, trailing []byte) {
	rest := bytes.TrimLeft(line, " \t")
	return line[:len(line)-len(rest)], rest[len(bytes.TrimRight(rest, " \t")):]
}

func editSpacing(s []byte) string {
	switch tabs := bytes.Count(s, []byte{'\t'}); {
	case len(s) == 0:
		return "none"
	case len(s) == 1 && tabs == 1:
		return "1 tab"
	case len(s) == 1:
		return "1 space"
	case tabs == 0:
		return fmt.Sprintf("%d spaces", len(s))
	case tabs == len(s):
		return fmt.Sprintf("%d tabs", tabs)
	case len(s) <= 32:
		return fmt.Sprintf("%q", s)
	default:
		return fmt.Sprintf("%d mixed spaces and tabs", len(s))
	}
}
