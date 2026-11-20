package phase6

import (
	"strings"
	"unicode"
)

// NormalizePresentationText removes formatting syntax that is meaningful in a
// model transcript but should not be displayed literally or spoken by a device.
// Runtime keeps the original model output in its ledger; Phase6 owns this
// user-facing projection.
func NormalizePresentationText(value string) string {
	if value == "" {
		return ""
	}
	value = stripMarkdownLinks(value)
	lines := strings.Split(value, "\n")
	for index, line := range lines {
		lines[index] = normalizePresentationLine(line)
	}
	normalized := strings.TrimSpace(strings.Join(lines, "\n"))
	if !hasSpeakableText(normalized) {
		return ""
	}
	return normalized
}

func hasSpeakableText(value string) bool {
	for _, character := range value {
		if unicode.IsLetter(character) || unicode.IsNumber(character) {
			return true
		}
	}
	return false
}

func normalizePresentationLine(line string) string {
	line = stripMarkdownLinePrefix(line)
	var result strings.Builder
	result.Grow(len(line))
	for _, character := range line {
		switch character {
		case '*', '_', '`', '~', '[', ']', '{', '}':
			continue
		case '|':
			result.WriteRune('，')
		case '\u200B', '\u200C', '\u200D', '\uFEFF':
			continue
		default:
			if unicode.IsControl(character) && character != '\t' {
				continue
			}
			result.WriteRune(character)
		}
	}
	return compactPresentationSpaces(result.String())
}

func stripMarkdownLinePrefix(line string) string {
	for {
		stripped := stripMarkdownLinePrefixOnce(line)
		if stripped == line {
			return line
		}
		line = stripped
	}
}

func stripMarkdownLinePrefixOnce(line string) string {
	leading := len(line) - len(strings.TrimLeft(line, " \t"))
	prefix, rest := line[:leading], line[leading:]
	if rest == "" {
		return prefix
	}
	if rest[0] == '#' {
		index := 0
		for index < len(rest) && rest[index] == '#' {
			index++
		}
		if index < len(rest) && (rest[index] == ' ' || rest[index] == '\t') {
			return prefix + strings.TrimLeft(rest[index:], " \t")
		}
	}
	if rest[0] == '>' && (len(rest) == 1 || rest[1] == ' ' || rest[1] == '\t') {
		return prefix + strings.TrimLeft(rest[1:], " \t")
	}
	if len(rest) >= 2 && (rest[0] == '-' || rest[0] == '+' || rest[0] == '*') &&
		(rest[1] == ' ' || rest[1] == '\t') {
		return prefix + strings.TrimLeft(rest[1:], " \t")
	}
	if strings.HasPrefix(rest, "• ") || strings.HasPrefix(rest, "•\t") {
		return prefix + strings.TrimLeft(rest[len("•"):], " \t")
	}
	return line
}

func stripMarkdownLinks(value string) string {
	var result strings.Builder
	result.Grow(len(value))
	for offset := 0; offset < len(value); {
		labelStart := offset
		if value[offset] == '!' && offset+1 < len(value) && value[offset+1] == '[' {
			labelStart++
		}
		if value[labelStart] != '[' {
			result.WriteByte(value[offset])
			offset++
			continue
		}
		labelEnd := strings.IndexByte(value[labelStart+1:], ']')
		if labelEnd < 0 {
			result.WriteByte(value[offset])
			offset++
			continue
		}
		labelEnd += labelStart + 1
		if labelEnd+1 >= len(value) || value[labelEnd+1] != '(' {
			result.WriteByte(value[offset])
			offset++
			continue
		}
		destinationEnd := strings.IndexByte(value[labelEnd+2:], ')')
		if destinationEnd < 0 {
			result.WriteByte(value[offset])
			offset++
			continue
		}
		destinationEnd += labelEnd + 2
		result.WriteString(value[labelStart+1 : labelEnd])
		offset = destinationEnd + 1
	}
	return result.String()
}

func compactPresentationSpaces(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	for _, punctuation := range []string{"，", "。", "！", "？", "；", "："} {
		value = strings.ReplaceAll(value, " "+punctuation, punctuation)
		value = strings.ReplaceAll(value, punctuation+" ", punctuation)
	}
	return value
}
