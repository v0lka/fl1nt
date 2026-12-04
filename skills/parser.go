package skills

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/v0lka/fl1nt/safeio"
	"gopkg.in/yaml.v3"
)

// skillNamePattern validates the skill name field per the agentskills.io spec:
// 1-64 chars, lowercase alphanumeric and hyphens, no leading/trailing hyphens.
var skillNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// ParseError describes a validation failure in a SKILL.md file.
type ParseError struct {
	Path    string
	Message string
}

// Error returns the validation failure message prefixed with the SKILL.md path.
func (e *ParseError) Error() string {
	return fmt.Sprintf("skill parse error (%s): %s", e.Path, e.Message)
}

// ParseSkill reads and validates a SKILL.md file, returning a Skill.
// dirPath is the absolute path to the skill directory (used for DirPath and name validation).
func ParseSkill(skillMDPath, dirPath string) (*Skill, error) {
	// safeio.ReadFile refuses a non-regular SKILL.md (a FIFO planted under
	// <workspace>/.agents/skills/<name>/) without blocking the open, and
	// refuses an oversized SKILL.md instead of reading it into memory.
	data, err := safeio.ReadFile(skillMDPath)
	if err != nil {
		return nil, fmt.Errorf("read SKILL.md: %w", err)
	}

	meta, body, err := parseFrontmatter(string(data))
	if err != nil {
		return nil, &ParseError{Path: skillMDPath, Message: err.Error()}
	}

	skill := &Skill{
		Metadata: *meta,
		Body:     body,
		DirPath:  dirPath,
	}

	if err := validateSkill(skill, dirPath); err != nil {
		return nil, &ParseError{Path: skillMDPath, Message: err.Error()}
	}

	return skill, nil
}

// parseFrontmatter splits a SKILL.md into YAML frontmatter and a markdown
// body. It is a deliberate copy of the agents package's frontmatter splitter
// (the two packages must not import each other); the copies must be kept in
// sync by hand.
//
// The opening delimiter must be the first line of the document — only an
// optional UTF-8 BOM and at most one leading blank line may precede it. Both
// delimiters must occupy a whole line: "---", optional spaces/tabs (invisible
// trailing whitespace, tolerated for compatibility with documents that carry
// it), an optional carriage return, then a newline (a closing delimiter at
// end-of-string, with optional trailing whitespace and an empty body, is also
// accepted). This rejects "---junk" and prevents arbitrary text before the
// opening "---" from being silently dropped.
func parseFrontmatter(content string) (*SkillMetadata, string, error) {
	if content == "" {
		return nil, "", errors.New("empty SKILL.md content")
	}

	// Only an optional UTF-8 BOM and at most one leading blank line may precede
	// the opening delimiter; leading text is still rejected rather than silently
	// dropped. A single blank first line is tolerated because it is invisible
	// (editors and copy-paste add one) and HEAD accepted it.
	doc := strings.TrimPrefix(content, "\ufeff")
	if rest, ok := strings.CutPrefix(doc, "\r\n"); ok {
		doc = rest
	} else if rest, ok := strings.CutPrefix(doc, "\n"); ok {
		doc = rest
	}

	// allowEOF on the opener only changes which error a truncated "---" gets:
	// a bare "---" at end-of-string is a valid opening line followed by a
	// missing closer (the empty remainder fails the check below), so the file
	// is reported as missing its closing delimiter rather than its opening.
	openLen := delimiterLineLen(doc, true)
	if openLen == 0 {
		return nil, "", errors.New("missing opening --- frontmatter delimiter")
	}
	rest := doc[openLen:]

	endIdx := findClosingFrontmatterDelim(rest)
	if endIdx < 0 {
		return nil, "", errors.New("missing closing --- frontmatter delimiter")
	}
	yamlContent := rest[:endIdx]
	body := rest[endIdx+delimiterLineLen(rest[endIdx:], true):]

	// Trim one leading blank line after the closing delimiter (the conventional
	// empty line separating frontmatter from the markdown body).
	switch {
	case strings.HasPrefix(body, "\r\n"):
		body = body[2:]
	case strings.HasPrefix(body, "\n"):
		body = body[1:]
	}

	var meta SkillMetadata
	if err := yaml.Unmarshal([]byte(yamlContent), &meta); err != nil {
		return nil, "", fmt.Errorf("invalid YAML frontmatter: %w", err)
	}

	return &meta, body, nil
}

// delimiterLineLen reports the length of a frontmatter delimiter line at the
// start of s — "---", optional spaces/tabs, then an optional carriage return
// and a newline. When allowEOF is true, a delimiter ending the string (with an
// empty body) is also accepted. It returns 0 when s does not start with a
// delimiter line, so trailing text such as "---junk" is rejected rather than
// treated as a delimiter; invisible trailing whitespace is tolerated so a
// hand-edited "--- " keeps parsing.
func delimiterLineLen(s string, allowEOF bool) int {
	if !strings.HasPrefix(s, "---") {
		return 0
	}
	rest := s[3:]
	// Trailing SPACES and TABS before the line end are invisible artefacts of
	// hand-edited markdown, so they are tolerated (as they were before the
	// delimiter grammar was tightened). Any other character still makes the
	// line a non-delimiter, so "---junk" is rejected.
	body := strings.TrimLeft(rest, " \t")
	pad := len(rest) - len(body)
	switch {
	case strings.HasPrefix(body, "\r\n"):
		return 3 + pad + 2
	case strings.HasPrefix(body, "\n"):
		return 3 + pad + 1
	case allowEOF && body == "":
		return 3 + pad
	case allowEOF && body == "\r":
		return 3 + pad + 1
	default:
		return 0
	}
}

// findClosingFrontmatterDelim returns the byte offset of the first frontmatter
// delimiter line in s, or -1 when there is none. s is the text following the
// opening delimiter line, and a delimiter is recognised only at the start of a
// line (offset 0 or immediately after '\n'), so "---" inside a YAML value is
// not mistaken for the closing delimiter.
func findClosingFrontmatterDelim(s string) int {
	for i := 0; i < len(s); i++ {
		if i > 0 && s[i-1] != '\n' {
			continue
		}
		if delimiterLineLen(s[i:], true) > 0 {
			return i
		}
	}
	return -1
}

// validateSkill checks all spec constraints on a parsed Skill.
// Note: the name regex permits consecutive hyphens (e.g. "a--b"); the
// agentskills.io spec wording is ambiguous on this point and the current
// pattern intentionally allows them.
func validateSkill(skill *Skill, dirPath string) error {
	// Name is required
	if skill.Metadata.Name == "" {
		return errors.New("name field is required")
	}

	// Name length 1-64
	if len(skill.Metadata.Name) > 64 {
		return fmt.Errorf("name must be at most 64 characters, got %d", len(skill.Metadata.Name))
	}

	// Name format: lowercase alphanumeric + hyphens, no leading/trailing hyphens
	// (consecutive hyphens are permitted, e.g. "a--b").
	if !skillNamePattern.MatchString(skill.Metadata.Name) {
		return fmt.Errorf("name %q must be lowercase alphanumeric with hyphens, no leading/trailing hyphens", skill.Metadata.Name)
	}

	// Name must match parent directory name
	dirName := filepath.Base(dirPath)
	if skill.Metadata.Name != dirName {
		return fmt.Errorf("name %q must match parent directory name %q", skill.Metadata.Name, dirName)
	}

	// Description is required
	if skill.Metadata.Description == "" {
		return errors.New("description field is required")
	}

	// Description max 1024 characters
	if len(skill.Metadata.Description) > 1024 {
		return fmt.Errorf("description must be at most 1024 characters, got %d", len(skill.Metadata.Description))
	}

	// Compatibility max 500 characters
	if len(skill.Metadata.Compatibility) > 500 {
		return fmt.Errorf("compatibility must be at most 500 characters, got %d", len(skill.Metadata.Compatibility))
	}

	return nil
}
