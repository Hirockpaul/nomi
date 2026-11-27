package mcp

type schema = map[string]any

func obj(required []string, props schema) schema {
	s := schema{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) schema { return schema{"type": "string", "description": desc} }

var toolDefs = []schema{
	{
		"name":        "exec",
		"description": "Run a command in the agent's isolated Linux computer (Debian, non-root user, working directory = workspace). Use `command` for a shell command line, or `argv` to run a program directly without a shell. Network access is disabled by default.",
		"inputSchema": obj(nil, schema{
			"command":     str("Shell command line, run with sh -c"),
			"argv":        schema{"type": "array", "items": schema{"type": "string"}, "description": "Program and arguments, run without a shell"},
			"timeout_sec": schema{"type": "integer", "minimum": 1, "maximum": 300, "description": "Default 30"},
		}),
	},
	{
		"name":        "read_file",
		"description": "Read a UTF-8 text file from the workspace (max 1 MiB).",
		"inputSchema": obj([]string{"path"}, schema{"path": str("Path relative to the workspace")}),
	},
	{
		"name":        "write_file",
		"description": "Write a text file in the workspace, creating parent directories. Overwrites unless append is true.",
		"inputSchema": obj([]string{"path", "content"}, schema{
			"path":    str("Path relative to the workspace"),
			"content": str("File content (max 1 MiB)"),
			"append":  schema{"type": "boolean"},
		}),
	},
	{
		"name":        "list_files",
		"description": "List a workspace directory.",
		"inputSchema": obj(nil, schema{"path": str("Directory relative to the workspace (default: root)")}),
	},
	{
		"name":        "checkpoint",
		"description": "Save the computer's current state (disk, workspace, browser profile) so it can be restored later. Take one before risky or destructive work. Restore it with the rollback tool.",
		"inputSchema": obj(nil, schema{"name": str("Optional lowercase name, e.g. before-migration"), "note": str("Optional note")}),
	},
	{
		"name":        "rollback",
		"description": "Restore the computer to a saved checkpoint, discarding everything done since. The current state is saved first as an automatic checkpoint. By default this needs a human to approve it, so the call may wait.",
		"inputSchema": obj([]string{"checkpoint"}, schema{"checkpoint": str("Checkpoint name from list_checkpoints")}),
	},
	{
		"name":        "list_checkpoints",
		"description": "List the computer's saved checkpoints.",
		"inputSchema": obj(nil, schema{}),
	},
	{
		"name":        "screenshot",
		"description": "Capture the computer's display as a PNG image.",
		"inputSchema": obj(nil, schema{}),
	},
	{
		"name":        "browser_navigate",
		"description": "Open a URL (http, https, file, data, about) in the computer's Chromium and wait for it to load.",
		"inputSchema": obj([]string{"url"}, schema{"url": str("URL to open")}),
	},
	{
		"name":        "browser_text",
		"description": "Return the visible text of the current browser page.",
		"inputSchema": obj(nil, schema{}),
	},
	{
		"name":        "browser_click",
		"description": "Click the first element matching a CSS selector on the current page.",
		"inputSchema": obj([]string{"selector"}, schema{"selector": str("CSS selector")}),
	},
	{
		"name":        "browser_type",
		"description": "Set the value of the input matching a CSS selector and fire input/change events.",
		"inputSchema": obj([]string{"selector", "text"}, schema{"selector": str("CSS selector"), "text": str("Text to enter")}),
	},
}
