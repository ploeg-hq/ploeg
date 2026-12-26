# Turns a Claude Code transcript, read as raw lines, into the entries of a
# Run's transcript (ADR-0090): what Claude said, thought, called and planned,
# and what its tools returned. Ploeg clamps and redacts every entry again, so
# text is cut well above its limit and never at it.
def kind: {Read: "read", Edit: "edit", Write: "edit", NotebookEdit: "edit", Bash: "execute",
  Grep: "search", Glob: "search", WebFetch: "fetch", WebSearch: "fetch"}[.] // "other";
def path: .file_path? // .notebook_path? // .path? // empty | strings;
def text: if type == "array" then [.[] | select(.type? == "text") | .text] | join("\n") else tostring end;
def title: ([.input | path] | first) as $p | if $p then "\(.name) \($p)" else .name end;
def entry:
  if .type == "text" then {kind: "message", text}
  elif .type == "thinking" then {kind: "thought", text: .thinking}
  elif .type == "tool_use" and .name == "TodoWrite" then
    {kind: "plan", plan: [.input.todos[]? | {content: (.content | tostring), status: (.status | tostring)}]}
  elif .type == "tool_use" then
    {kind: "tool_call", toolCallId: .id, title: ((.input.description? | strings) // title), toolKind: (.name | kind), status: "in_progress",
      input: ((.input | .command? // .file_path? // .pattern? // .query? // .url? // tojson) | tostring | .[:2000]), paths: [.input | path]}
  elif .type == "tool_result" then
    {kind: "tool_call", toolCallId: .tool_use_id, status: (if .is_error == true then "failed" else "completed" end)},
    {kind: "tool_output", toolCallId: .tool_use_id, text: (.content | text)}
  else empty end
  | if has("text") then select(.text != "" and .text != null) | .text |= .[:8000] else . end;
foreach (
  inputs | fromjson? | select((.type? == "assistant" or .type? == "user") and .isSidechain != true and (.message.content | type) == "array")
  | .timestamp as $at | .type as $from | .message.content[] | select($from == "assistant" or .type? == "tool_result") | entry | .at = $at
) as $e ({seq: 0, calls: {}};
  .seq += 1
  | if $e.kind != "tool_call" then .out = $e
    elif $e.title then .calls[$e.toolCallId] = ($e | {title, toolKind, input, paths}) | .out = $e
    else .out = (.calls[$e.toolCallId] // {}) + $e end;
  .out + {seq})
