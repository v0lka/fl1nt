package skills

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/v0lka/fl1nt/safeio"
	"github.com/v0lka/fl1nt/tools"
)

const toolReadSkillResourceDesc = `Purpose: read a resource file bundled with an activated skill — its reference material, scripts, or other supporting files — by skill name and a path relative to that skill's directory.
Use when: a skill's instructions point you at a bundled file (e.g. "see references/api.md"); the skill must already be active on the current request, otherwise it is not addressable.
Inputs: skill (name of the active skill that contains the resource) — required; path (relative path within the skill directory, e.g. 'references/api.md', 'scripts/setup.sh') — required; neither has a default.
Outputs: the resource file's raw contents as text.
Example: skill="pdf-processing", path="references/forms.md".
Anti-example: an empty {} call is invalid — both skill and path are required; not for reading a skill's instruction body (already injected into your prompt) or arbitrary workspace files (use read_file with a path); only active skills resolve, and paths that escape the skill directory are rejected.`

// SkillPathResolver resolves a skill name to its directory path.
// Returns ("", false) if the skill is not found or not active.
// The context carries the per-session activation state (see ActiveSkills in core).
type SkillPathResolver func(ctx context.Context, skillName string) (dirPath string, ok bool)

// ReadSkillResourceTool reads files from activated skill directories.
type ReadSkillResourceTool struct {
	*tools.BaseTool
	resolvePath SkillPathResolver
}

// NewReadSkillResourceTool creates a tool that reads resources from skill directories.
func NewReadSkillResourceTool(resolver SkillPathResolver) *ReadSkillResourceTool {
	return &ReadSkillResourceTool{
		BaseTool: &tools.BaseTool{
			ToolName:        "read_skill_resource",
			ToolGroup:       tools.GroupSystem,
			ToolDescription: toolReadSkillResourceDesc,
			Schema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"skill": {
						"type": "string",
						"description": "Name of the active skill containing the resource."
					},
					"path": {
						"type": "string",
						"description": "Relative path within the skill directory (e.g., 'references/api.md', 'scripts/setup.sh')."
					}
				},
				"required": ["skill", "path"]
			}`),
			Policy: tools.PolicyAlwaysAllow, // skill resources are read-only, safe
		},
		resolvePath: resolver,
	}
}

// readSkillResourceInput holds the parsed tool input.
type readSkillResourceInput struct {
	Skill string `json:"skill"`
	Path  string `json:"path"`
}

// Execute reads the requested resource file from the skill directory.
func (t *ReadSkillResourceTool) Execute(ctx context.Context, input json.RawMessage) (tools.ToolResult, error) {
	if t.resolvePath == nil {
		return tools.ErrorResult("skill resolver is not available"), nil
	}

	var parsed readSkillResourceInput
	if err := json.Unmarshal(input, &parsed); err != nil {
		return tools.ParseInputError(err)
	}

	// Missing required parameters are argument-contract rejections, so they
	// carry the typed invalid_call class (tools.InvalidCallResult) rather than
	// the unspecified zero class: the model must fix the call, not retry it.
	if parsed.Skill == "" {
		return tools.InvalidCallResult("skill name is required"), nil
	}
	if parsed.Path == "" {
		return tools.InvalidCallResult("resource path is required"), nil
	}

	// Resolve the skill's directory path via the manager
	skillDir, ok := t.resolvePath(ctx, parsed.Skill)
	if !ok {
		return tools.ErrorResult("skill %q not found or not active", parsed.Skill), nil
	}

	// Resolve the resource path safely (prevent path traversal)
	absPath, err := SafeResolvePath(ctx, skillDir, parsed.Path)
	if err != nil {
		return tools.ErrorResult("invalid resource path: %v", err), nil
	}

	// Read the file. safeio.ReadFile refuses a non-regular path (a FIFO or
	// device planted inside a skill directory) without blocking the open, and
	// refuses a file larger than its read cap instead of slurping it into
	// memory.
	data, err := safeio.ReadFile(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return tools.ErrorResult("resource %q not found in skill %q", parsed.Path, parsed.Skill), nil
		}
		if errors.Is(err, safeio.ErrTooLarge) {
			return tools.ErrorResult("resource %q in skill %q exceeds the %d byte read limit", parsed.Path, parsed.Skill, safeio.DefaultMaxFileSize), nil
		}
		return tools.ErrorResult("failed to read resource: %v", err), nil
	}

	return tools.ToolResult{Content: string(data)}, nil
}
