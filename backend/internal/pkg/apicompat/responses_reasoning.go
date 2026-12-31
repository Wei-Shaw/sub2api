package apicompat

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// responsesReasoningText prefers the visible summary, falling back to raw
// reasoning text from compatible upstreams that leave the summary empty.
func responsesReasoningText(joiner *ReasoningJoiner, index int, item ResponsesOutput) string {
	var text strings.Builder
	for part, summary := range item.Summary {
		if summary.Type == "summary_text" {
			_, _ = text.WriteString(joiner.Join(index, part, summary.Text))
		}
	}
	if text.Len() == 0 {
		for _, part := range item.Content {
			if part.Type == "reasoning_text" {
				_, _ = text.WriteString(joiner.Join(index, 0, part.Text))
			}
		}
	}
	return text.String()
}

// ReasoningJoiner puts a blank line where reasoning text moves to another summary
// part, of the same item or the next, unless there is whitespace on either side.
type ReasoningJoiner struct {
	item, part int
	last       rune
}

// Join returns text, a piece of the given part, with the blank line due before it.
// Raw reasoning text counts as part 0.
func (j *ReasoningJoiner) Join(item, part int, text string) string {
	if text == "" {
		return ""
	}
	first, _ := utf8.DecodeRuneInString(text)
	moved := j.last != 0 && (item != j.item || part != j.part)
	if moved && !unicode.IsSpace(j.last) && !unicode.IsSpace(first) {
		text = "\n\n" + text
	}
	j.item, j.part = item, part
	j.last, _ = utf8.DecodeLastRuneInString(text)
	return text
}
