package server

import (
	"fmt"
	"strings"
)

// dev_edit_file asks for old_text to match exactly. Models often get the
// whitespace wrong (trailing spaces, CRLF, spaces for tabs) and then have to
// read the whole file again to find out why. These helpers look for the text
// line by line with whitespace relaxed: a unique match that differs only in
// trailing whitespace or line endings is applied, anything looser is reported
// with the file's real text so the next attempt can copy it.

// developerLine is one line of a file with its byte span (end excludes the
// line break).
type developerLine struct {
	start, end int
	text       string
}

func developerSplitLines(content string) []developerLine {
	var lines []developerLine
	start := 0
	for start <= len(content) {
		i := strings.IndexByte(content[start:], '\n')
		if i < 0 {
			if start < len(content) {
				lines = append(lines, developerLine{start: start, end: len(content), text: content[start:]})
			}
			break
		}
		end := start + i
		text := content[start:end]
		if strings.HasSuffix(text, "\r") {
			end--
			text = text[:len(text)-1]
		}
		lines = append(lines, developerLine{start: start, end: end, text: text})
		start += i + 1
	}
	return lines
}

// developerLooseMatch is a run of whole lines that matches old_text under a
// relaxed comparison. first is the 1-based line number.
type developerLooseMatch struct {
	first, count int
	start, end   int
}

// developerLooseMatches finds old_text as whole lines of content, comparing
// each line after norm. A match ends at the last line's text, or after its
// line break when old_text ends with one.
func developerLooseMatches(content, oldText string, norm func(string) string) []developerLooseMatch {
	trailingBreak := strings.HasSuffix(oldText, "\n")
	want := strings.Split(strings.TrimSuffix(oldText, "\n"), "\n")
	blank := true
	for i := range want {
		want[i] = norm(strings.TrimSuffix(want[i], "\r"))
		if want[i] != "" {
			blank = false
		}
	}
	if blank {
		return nil
	}
	lines := developerSplitLines(content)
	var matches []developerLooseMatch
	for i := 0; i+len(want) <= len(lines); i++ {
		ok := true
		for j, w := range want {
			if norm(lines[i+j].text) != w {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		last := lines[i+len(want)-1]
		end := last.end
		if trailingBreak {
			if nl := strings.IndexByte(content[end:], '\n'); nl >= 0 {
				end += nl + 1
			}
		}
		matches = append(matches, developerLooseMatch{first: i + 1, count: len(want), start: lines[i].start, end: end})
	}
	return matches
}

func developerTrimRight(s string) string { return strings.TrimRight(s, " \t") }

// developerCollapseSpace drops indentation and folds runs of blanks, so tabs
// against spaces and re-indented code still compare equal.
func developerCollapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// developerLooseReplace applies an edit whose old_text differs from the file
// only in trailing whitespace or line endings. It reports ok=false when there
// is no such match or more than one; new_text takes the file's line endings.
func developerLooseReplace(content, oldText, newText string) (string, bool) {
	matches := developerLooseMatches(content, oldText, developerTrimRight)
	if len(matches) != 1 {
		return "", false
	}
	m := matches[0]
	if strings.Contains(content[m.start:m.end], "\r\n") && !strings.Contains(newText, "\r\n") {
		newText = strings.ReplaceAll(newText, "\n", "\r\n")
	}
	return content[:m.start] + newText + content[m.end:], true
}

// developerEditNotFound explains a failed match. When the text is there with
// different indentation or spacing it shows the file's lines (at most three
// places) so the model can copy them instead of reading the file again.
func developerEditNotFound(rel, content, oldText string) error {
	matches := developerLooseMatches(content, oldText, developerCollapseSpace)
	if len(matches) == 0 {
		hint := ""
		if first := developerFirstLine(oldText); first != "" {
			if n := developerLineContaining(content, first); n > 0 {
				hint = fmt.Sprintf(" Its first line appears at line %d, so a later line differs.", n)
			}
		}
		return fmt.Errorf("old_text was not found in %s.%s Read the file again (dev_read_file with offset) and copy the exact text without line-number prefixes", rel, hint)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "old_text was not found exactly in %s, but it matches when indentation and spacing are ignored", rel)
	if len(matches) > 1 {
		fmt.Fprintf(&b, " (%d places)", len(matches))
	}
	b.WriteString(". The file has (tabs shown as \\t):")
	lines := developerSplitLines(content)
	for i, m := range matches {
		if i == 3 {
			fmt.Fprintf(&b, "\n[%d more places]", len(matches)-3)
			break
		}
		fmt.Fprintf(&b, "\n--- lines %d-%d:", m.first, m.first+m.count-1)
		for _, line := range lines[m.first-1 : m.first-1+m.count] {
			b.WriteString("\n" + strings.ReplaceAll(line.text, "\t", `\t`))
		}
	}
	b.WriteString("\nCopy these lines exactly as old_text and indent new_text the same way")
	return fmt.Errorf("%s", b.String())
}

func developerFirstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// developerLineContaining returns the 1-based line whose trimmed text equals
// target, or 0.
func developerLineContaining(content, target string) int {
	for i, line := range developerSplitLines(content) {
		if strings.TrimSpace(line.text) == target {
			return i + 1
		}
	}
	return 0
}
