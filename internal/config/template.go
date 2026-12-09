package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// CommitTemplateData holds dynamic values substituted into commit_message_template.
type CommitTemplateData struct {
	Host   string
	Repo   string
	Branch string
	Files  []string
	Now    time.Time
}

var validCommitTemplateVars = map[string]struct{}{
	"host":      {},
	"repo":      {},
	"branch":    {},
	"count":     {},
	"files":     {},
	"summary":   {},
	"date":      {},
	"time":      {},
	"timestamp": {},
}

// CommitTemplateVars returns the list of supported template placeholder names.
func CommitTemplateVars() []string {
	return []string{"host", "repo", "branch", "count", "files", "summary", "date", "time", "timestamp"}
}

// ValidateCommitMessageTemplate checks that tpl is non-empty, single-line,
// and only references supported {{placeholder}} tokens.
func ValidateCommitMessageTemplate(tpl string) error {
	s := strings.TrimSpace(tpl)
	if s == "" {
		return fmt.Errorf("commit_message_template must not be empty")
	}
	if strings.ContainsAny(s, "\r\n") {
		return fmt.Errorf("commit_message_template must be a single line")
	}

	rest := s
	for {
		open := strings.Index(rest, "{{")
		closeIdx := strings.Index(rest, "}}")
		if open == -1 && closeIdx == -1 {
			break
		}
		if open == -1 || (closeIdx != -1 && closeIdx < open) {
			return fmt.Errorf("commit_message_template has unmatched '}}'")
		}
		rest = rest[open+2:]
		end := strings.Index(rest, "}}")
		if end == -1 {
			return fmt.Errorf("commit_message_template has unclosed '{{'")
		}
		name := strings.TrimSpace(rest[:end])
		if _, ok := validCommitTemplateVars[name]; !ok {
			return fmt.Errorf("commit_message_template has unknown placeholder {{%s}} (valid: %s)",
				name, strings.Join(CommitTemplateVars(), ", "))
		}
		rest = rest[end+2:]
	}
	return nil
}

// RenderCommitMessage renders tpl with CommitTemplateData.
// If tpl is empty, DefaultCommitMessageTemplate is used.
func RenderCommitMessage(tpl string, data CommitTemplateData) string {
	s := strings.TrimSpace(tpl)
	if s == "" {
		s = DefaultCommitMessageTemplate
	}
	host := sanitizeSingleLine(strings.TrimSpace(data.Host))
	if host == "" {
		host = "local"
	}
	repo := sanitizeSingleLine(strings.TrimSpace(data.Repo))
	if repo == "" {
		repo = "repo"
	}
	branch := sanitizeSingleLine(strings.TrimSpace(data.Branch))
	if branch == "" {
		branch = "main"
	}
	now := data.Now
	if now.IsZero() {
		now = time.Now()
	}

	filesPreview, summary := summarizeFiles(data.Files)

	var out strings.Builder
	rest := s
	for {
		open := strings.Index(rest, "{{")
		if open == -1 {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:open])
		rest = rest[open+2:]
		end := strings.Index(rest, "}}")
		if end == -1 {
			out.WriteString("{{")
			out.WriteString(rest)
			break
		}
		key := strings.TrimSpace(rest[:end])
		switch key {
		case "host":
			out.WriteString(host)
		case "repo":
			out.WriteString(repo)
		case "branch":
			out.WriteString(branch)
		case "count":
			out.WriteString(strconv.Itoa(len(data.Files)))
		case "files":
			out.WriteString(filesPreview)
		case "summary":
			out.WriteString(summary)
		case "date":
			out.WriteString(now.Format("2006-01-02"))
		case "time":
			out.WriteString(now.Format("15:04:05"))
		case "timestamp":
			out.WriteString(now.Format(time.RFC3339))
		default:
			out.WriteString("{{")
			out.WriteString(rest[:end])
			out.WriteString("}}")
		}
		rest = rest[end+2:]
	}

	rendered := strings.TrimSpace(sanitizeSingleLine(out.String()))
	if rendered == "" {
		return strings.TrimSpace(sanitizeSingleLine(fmt.Sprintf("sync(%s): %s", host, summary)))
	}
	return rendered
}

func sanitizeSingleLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	lastValid := 0
	for idx := range s {
		if idx > maxBytes {
			break
		}
		lastValid = idx
	}
	return s[:lastValid]
}

const (
	maxSummaryFilesListed = 10
	maxPreviewItems       = 3
	maxPreviewItemLen     = 36
	maxPreviewChars       = 50
)

func summarizeFiles(files []string) (preview string, summary string) {
	n := len(files)
	if n == 0 {
		return "none", "update"
	}

	preview = buildCompactFilePreview(files)
	unit := "files"
	if n == 1 {
		unit = "file"
	}

	// For bulk/high-churn updates, skip noisy arbitrary filenames and summarize by count (plus shared top folder if any).
	if n > maxSummaryFilesListed {
		if dir := commonTopDir(files); dir != "" {
			return preview, fmt.Sprintf("%d files in %s/", n, dir)
		}
		return preview, fmt.Sprintf("%d files", n)
	}

	return preview, fmt.Sprintf("%d %s (%s)", n, unit, preview)
}

func buildCompactFilePreview(files []string) string {
	n := len(files)
	if n == 0 {
		return "none"
	}

	var shown []string
	used := 0
	for i := 0; i < n && i < maxPreviewItems; i++ {
		label := compactPathLabel(files[i])
		addLen := len(label)
		if len(shown) > 0 {
			addLen += 2 // ", "
		}
		if len(shown) > 0 && used+addLen > maxPreviewChars {
			break
		}
		shown = append(shown, label)
		used += addLen
	}

	out := strings.Join(shown, ", ")
	if rem := n - len(shown); rem > 0 {
		out += fmt.Sprintf(", +%d", rem)
	}
	return out
}

func compactPathLabel(raw string) string {
	p := sanitizeSingleLine(strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "./"))
	if len(p) <= maxPreviewItemLen {
		return p
	}
	base := p
	if idx := strings.LastIndex(p, "/"); idx >= 0 && idx+1 < len(p) {
		base = p[idx+1:]
	}
	if len(base) <= maxPreviewItemLen {
		return base
	}
	return truncateUTF8Bytes(base, maxPreviewItemLen-3) + "..."
}

func commonTopDir(files []string) string {
	top := ""
	for _, raw := range files {
		p := sanitizeSingleLine(strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "./"))
		slash := strings.IndexByte(p, '/')
		if slash <= 0 {
			return ""
		}
		dir := p[:slash]
		if top == "" {
			top = dir
		} else if top != dir {
			return ""
		}
	}
	if len(top) > maxPreviewItemLen {
		return ""
	}
	return top
}
