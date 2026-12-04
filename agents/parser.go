package agents

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/v0lka/fl1nt/safeio"
	"gopkg.in/yaml.v3"
)

// agentNamePattern validates the agent name field: lowercase alphanumeric and
// hyphens, no leading/trailing hyphens. Same shape as the skill name pattern.
var agentNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// ParseError describes a validation failure in an AGENT.md file.
type ParseError struct {
	Path    string
	Message string
}

// Error returns the validation failure message prefixed with the AGENT.md path.
func (e *ParseError) Error() string {
	return fmt.Sprintf("agent parse error (%s): %s", e.Path, e.Message)
}

// ParseAgent reads and validates an AGENT.md file, returning an Agent.
// agentMDPath is the path to AGENT.md; dirPath is the absolute path to the
// agent directory (used for DirPath and to validate that name == dir name).
func ParseAgent(agentMDPath, dirPath string) (*Agent, error) {
	// safeio.ReadFile refuses a non-regular AGENT.md (a FIFO planted under
	// <workspace>/.agents/agents/<name>/) without blocking the open, and
	// refuses an oversized AGENT.md instead of reading it into memory.
	data, err := safeio.ReadFile(agentMDPath)
	if err != nil {
		return nil, fmt.Errorf("read AGENT.md: %w", err)
	}

	meta, body, err := parseFrontmatter(string(data))
	if err != nil {
		return nil, &ParseError{Path: agentMDPath, Message: err.Error()}
	}

	agent := &Agent{
		Metadata: *meta,
		Body:     body,
		DirPath:  dirPath,
	}

	if err := validateAgent(agent, dirPath); err != nil {
		return nil, &ParseError{Path: agentMDPath, Message: err.Error()}
	}

	return agent, nil
}

// parseFrontmatter splits an AGENT.md into YAML frontmatter and a markdown
// body. It is a deliberate copy of the skills package's frontmatter splitter
// so this package stays self-contained (it must not import the skills
// package); the two copies must be kept in sync by hand.
//
// The opening delimiter must be the first line of the document — only an
// optional UTF-8 BOM and at most one leading blank line may precede it. Both
// delimiters must occupy a whole line: "---", optional spaces/tabs (invisible
// trailing whitespace, tolerated for compatibility with documents that carry
// it), an optional carriage return, then a newline (a closing delimiter at
// end-of-string, with optional trailing whitespace and an empty body, is also
// accepted). This rejects "---junk" and prevents arbitrary text before the
// opening "---" from being silently dropped.
//
// Unknown frontmatter keys are silently ignored: yaml.Unmarshal populates only
// the fields modeled on AgentMetadata and leaves the rest, so not-yet-supported
// fields do not cause a parse error.
func parseFrontmatter(content string) (*AgentMetadata, string, error) {
	if content == "" {
		return nil, "", errors.New("empty AGENT.md content")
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

	var meta AgentMetadata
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

// validateAgent checks the v1 spec constraints on a parsed Agent. The required
// fields are validated: name (present, regex, matches directory) and
// description (present). The declarative comma-lists (`tools`, `skills`) are
// validated fail-closed. Unknown fields are intentionally not checked.
func validateAgent(agent *Agent, dirPath string) error {
	// Name is required.
	if agent.Metadata.Name == "" {
		return errors.New("name field is required")
	}

	// Name format: lowercase alphanumeric + hyphens, no leading/trailing hyphens.
	if !agentNamePattern.MatchString(agent.Metadata.Name) {
		return fmt.Errorf("name %q must be lowercase alphanumeric with hyphens, no leading/trailing hyphens", agent.Metadata.Name)
	}

	// Name must match the parent directory name.
	dirName := filepath.Base(dirPath)
	if agent.Metadata.Name != dirName {
		return fmt.Errorf("name %q must match parent directory name %q", agent.Metadata.Name, dirName)
	}

	// Description is required.
	if agent.Metadata.Description == "" {
		return errors.New("description field is required")
	}

	// Tools: "all"/"read-only"/group-list — unknown groups fail the profile
	// (fail-closed: a typo must not silently grant or drop capabilities).
	if err := validateToolsField(agent.Metadata.Tools); err != nil {
		return err
	}

	// Skills: comma-list of skill names — empty items, duplicates, and names
	// that are not valid skill-name shapes fail the profile (fail-closed: a
	// typo must not silently change which skills a subagent gets).
	if err := validateSkillsField(agent.Metadata.Skills); err != nil {
		return err
	}

	return nil
}
