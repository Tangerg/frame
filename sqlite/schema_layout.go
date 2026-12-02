package sqlite

import "strings"

const (
	schemaSpace      = " \t\n\r\f"
	schemaSeparators = "(),;"
)

// SQLite retains the source layout in its catalog. Ignore spacing and comments
// at structural boundaries while preserving quoted text and adjacent SQL bytes.
func schemaLayout(statement string) []string {
	var parts []string
	remaining := statement
	for {
		remaining = strings.TrimLeft(remaining, schemaSpace)
		if remaining == "" {
			break
		}
		if after, comment := strings.CutPrefix(remaining, "--"); comment {
			_, remaining, _ = strings.Cut(after, "\n")
			continue
		}
		if after, comment := strings.CutPrefix(remaining, "/*"); comment {
			_, remaining, _ = strings.Cut(after, "*/")
			continue
		}
		if strings.IndexByte(schemaSeparators, remaining[0]) >= 0 {
			parts = append(parts, remaining[:1])
			remaining = remaining[1:]
			continue
		}
		length := schemaRun(remaining)
		parts = append(parts, remaining[:length])
		remaining = remaining[length:]
	}
	if len(parts) > 1 && strings.EqualFold(parts[1], "virtual") {
		// SQLite passes these arguments to the virtual table module as text.
		return []string{statement}
	}
	return parts
}

func schemaRun(sql string) int {
	for offset := 0; offset < len(sql); {
		part := sql[offset:]
		if strings.IndexByte(schemaSpace+schemaSeparators, part[0]) >= 0 ||
			strings.HasPrefix(part, "--") || strings.HasPrefix(part, "/*") {
			return offset
		}
		switch part[0] {
		case '\'', '"', '`', '[':
			offset += schemaQuotedLength(part)
		default:
			offset++
		}
	}
	return len(sql)
}

func schemaQuotedLength(sql string) int {
	quote := sql[0]
	if quote == '[' {
		if end := strings.IndexByte(sql, ']'); end >= 0 {
			return end + 1
		}
		return len(sql)
	}
	for end := 1; end < len(sql); end++ {
		if sql[end] != quote {
			continue
		}
		if end+1 == len(sql) || sql[end+1] != quote {
			return end + 1
		}
		end++
	}
	return len(sql)
}
