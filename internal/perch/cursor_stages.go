package perch

import (
	"fmt"
	"strings"
)

// cursorStageProfile is the Cursor-native tool policy for one Stage.
type cursorStageProfile struct {
	tools []string
}

var designCursorTools = []string{"read", "grep", "glob", "ls", "edit"}
var reviewCursorTools = []string{"read", "grep", "glob", "ls"}

var cursorStages = map[string]cursorStageProfile{
	"rate":             {tools: nil},
	"spec":             {tools: designCursorTools},
	"grill":            {tools: designCursorTools},
	"plan":             {tools: designCursorTools},
	"implement":        {tools: designCursorTools},
	"fix":              {tools: designCursorTools},
	"review-standards": {tools: reviewCursorTools},
	"review-spec":      {tools: reviewCursorTools},
	"deliver":          {tools: reviewCursorTools},
}

// supportedCursorStage refuses Stages not unlocked on the Cursor backend.
func supportedCursorStage(stage string) error {
	if _, ok := cursorStages[stage]; ok {
		return nil
	}
	return fmt.Errorf("cursor backend does not support Stage %q", stage)
}

// cursorSteering is Stage steering with bare Skill folder names (no plugin namespace)
// and Cursor custom-tool write instructions for review/deliver.
func cursorSteering(stage string) string {
	s := stageRunners[stage].steering
	s = strings.ReplaceAll(s, "mattpocock-skills:", "")
	switch stage {
	case "review-standards", "review-spec":
		s = strings.ReplaceAll(s,
			"Write the findings to the findings file named in the prompt, and change no\nother file.",
			"Write the findings with the write_findings custom tool, and change no\nother file.")
	case "deliver":
		s = strings.ReplaceAll(s,
			"Write the description to the pr.md file named in the\nprompt: the first line is \"# <title>\", a short title, then a blank line, then\nthe body in the Skill's template.",
			"Write the description with the write_pr_text custom tool: the first line is \"# <title>\", a short title, then a blank line, then\nthe body in the Skill's template.")
	}
	return s
}

func (r *cursorRunner) agentOptions(request StageRequest) map[string]any {
	profile := cursorStages[request.Stage]
	names := profile.tools
	if names == nil {
		names = []string{}
	}
	local := map[string]any{
		"cwd":            []string{request.Directory},
		"settingSources": []string{"SETTING_SOURCE_USER"},
	}
	sel := r.toolSelection(request)
	if defs := cursorCustomToolDefs(sel, request.AllowedCommands); len(defs) > 0 {
		local["customTools"] = defs
		// Custom tools ride on MCP; keep the group allowed when any are selected.
		if !containsString(names, "mcp") {
			names = append(append([]string(nil), names...), "mcp")
		}
	}
	return map[string]any{
		"apiKey":          r.token,
		"model":           r.modelSpec(request),
		"local":           local,
		"tools":           map[string]any{"names": names},
		"disallowedTools": cursorDisallowedTools(),
	}
}
