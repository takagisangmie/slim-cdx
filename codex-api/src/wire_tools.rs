//! Shared tool schema conversion and namespace mapping for non-Responses wire APIs
//! (`WireApi::Anthropic` and `WireApi::Chat`).

use serde_json::Value;
use serde_json::json;
use std::collections::HashMap;
use std::collections::HashSet;

const MAX_WIRE_TOOL_NAME_LEN: usize = 64;
const FREEFORM_NOTICE: &str = "This is a FREEFORM tool, so do not wrap the patch in JSON.";

#[derive(Debug, Clone)]
pub(crate) struct WireToolSpec {
    pub wire_name: String,
    pub description: String,
    pub input_schema: Value,
}

#[derive(Debug, Default, Clone)]
pub struct WireToolMap {
    pub custom_tool_names: HashSet<String>,
    pub tool_search_names: HashSet<String>,
    pub wire_to_qualified: HashMap<String, (Option<String>, String)>,
    pub qualified_to_wire: HashMap<(Option<String>, String), String>,
}

impl WireToolMap {
    pub fn is_custom(&self, wire_name: &str) -> bool {
        self.custom_tool_names.contains(wire_name)
    }

    pub fn is_tool_search(&self, wire_name: &str) -> bool {
        self.tool_search_names.contains(wire_name)
    }

    pub fn decode_name(&self, wire_name: &str) -> (Option<String>, String) {
        self.wire_to_qualified
            .get(wire_name)
            .cloned()
            .unwrap_or_else(|| (None, wire_name.to_string()))
    }

    pub fn encode_name(&self, namespace: Option<&str>, name: &str) -> String {
        let normalized_ns = normalize_namespace(namespace).map(str::to_string);
        if let Some(wire) = self
            .qualified_to_wire
            .get(&(normalized_ns.clone(), name.to_string()))
        {
            return wire.clone();
        }
        default_wire_name(normalized_ns.as_deref(), name)
    }
}

pub(crate) fn convert_tools(
    tools: Option<&crate::ResponsesApiTools>,
) -> (Vec<WireToolSpec>, WireToolMap) {
    let Some(raw) = tools else {
        return (Vec::new(), WireToolMap::default());
    };
    let Ok(values) = serde_json::from_str::<Vec<Value>>(raw.as_raw_value().get()) else {
        return (Vec::new(), WireToolMap::default());
    };

    let mut out = Vec::new();
    let mut map = WireToolMap::default();
    let mut used_names = HashSet::new();

    for tool in values {
        let kind = tool.get("type").and_then(Value::as_str).unwrap_or("");
        match kind {
            "function" | "custom" => {
                push_member_tool(None, None, &tool, &mut out, &mut map, &mut used_names);
            }
            "tool_search" => {
                if tool.get("execution").and_then(Value::as_str).unwrap_or("client") == "client" {
                    let wire_name = allocate_wire_name(None, "tool_search", &mut used_names);
                    let description = tool
                        .get("description")
                        .and_then(Value::as_str)
                        .unwrap_or("Search deferred tools with BM25.")
                        .to_string();
                    let input_schema = tool
                        .get("parameters")
                        .cloned()
                        .unwrap_or_else(|| json!({ "type": "object", "properties": { "query": { "type": "string" } }, "required": ["query"] }));
                    map.tool_search_names.insert(wire_name.clone());
                    let qualified = (None, "tool_search".to_string());
                    map.wire_to_qualified
                        .insert(wire_name.clone(), qualified.clone());
                    map.qualified_to_wire.insert(qualified, wire_name.clone());
                    out.push(WireToolSpec {
                        wire_name,
                        description,
                        input_schema,
                    });
                }
            }
            "namespace" => {
                let Some(ns_name) = tool.get("name").and_then(Value::as_str) else {
                    continue;
                };
                let ns_desc = tool
                    .get("description")
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty());
                let Some(members) = tool.get("tools").and_then(Value::as_array) else {
                    continue;
                };
                for member in members {
                    push_member_tool(
                        Some(ns_name),
                        ns_desc,
                        member,
                        &mut out,
                        &mut map,
                        &mut used_names,
                    );
                }
            }
            _ => {}
        }
    }

    (out, map)
}

fn push_member_tool(
    namespace: Option<&str>,
    namespace_desc: Option<&str>,
    tool: &Value,
    out: &mut Vec<WireToolSpec>,
    map: &mut WireToolMap,
    used_names: &mut HashSet<String>,
) {
    let kind = tool.get("type").and_then(Value::as_str).unwrap_or("");
    let Some(orig_name) = tool.get("name").and_then(Value::as_str) else {
        return;
    };
    let normalized_ns = normalize_namespace(namespace).map(str::to_string);
    let wire_name = allocate_wire_name(normalized_ns.as_deref(), orig_name, used_names);

    match kind {
        "function" => {
            let mut description = tool
                .get("description")
                .and_then(Value::as_str)
                .unwrap_or("")
                .to_string();
            if description.trim().is_empty()
                && let Some(ns_desc) = namespace_desc
            {
                description = ns_desc.to_string();
            }
            let input_schema = tool
                .get("parameters")
                .cloned()
                .unwrap_or_else(|| json!({ "type": "object", "properties": {} }));
            out.push(WireToolSpec {
                wire_name: wire_name.clone(),
                description,
                input_schema,
            });
        }
        "custom" => {
            map.custom_tool_names.insert(wire_name.clone());
            let raw_desc = tool
                .get("description")
                .and_then(Value::as_str)
                .unwrap_or("");
            let format_def = tool
                .pointer("/format/definition")
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty());
            let description = adapt_custom_tool_description(orig_name, raw_desc, format_def);
            let input_desc = if orig_name == "apply_patch" {
                "Raw V4A patch text starting with `*** Begin Patch` and ending with `*** End Patch`."
            } else {
                "Raw tool input text"
            };
            out.push(WireToolSpec {
                wire_name: wire_name.clone(),
                description,
                input_schema: json!({
                    "type": "object",
                    "properties": {
                        "input": {
                            "type": "string",
                            "description": input_desc
                        }
                    },
                    "required": ["input"]
                }),
            });
        }
        _ => return,
    }

    let qualified = (normalized_ns, orig_name.to_string());
    map.wire_to_qualified
        .insert(wire_name.clone(), qualified.clone());
    map.qualified_to_wire.insert(qualified, wire_name);
}

fn normalize_namespace(namespace: Option<&str>) -> Option<&str> {
    namespace.filter(|ns| !ns.is_empty() && *ns != "functions")
}

fn default_wire_name(namespace: Option<&str>, name: &str) -> String {
    let raw = match namespace {
        Some(ns) => format!("{ns}__{name}"),
        None => name.to_string(),
    };
    sanitize_wire_name(&raw, MAX_WIRE_TOOL_NAME_LEN)
}

fn allocate_wire_name(
    namespace: Option<&str>,
    name: &str,
    used_names: &mut HashSet<String>,
) -> String {
    let base = default_wire_name(namespace, name);
    if used_names.insert(base.clone()) {
        return base;
    }
    for idx in 2.. {
        let suffix = format!("_{idx}");
        let prefix_max = MAX_WIRE_TOOL_NAME_LEN.saturating_sub(suffix.len());
        let candidate = format!("{}{}", truncate_ascii(&base, prefix_max), suffix);
        if used_names.insert(candidate.clone()) {
            return candidate;
        }
    }
    unreachable!("unbounded counter always finds a unique tool name")
}

fn sanitize_wire_name(raw: &str, max_len: usize) -> String {
    let mut sanitized: String = raw
        .chars()
        .map(|ch| {
            if ch.is_ascii_alphanumeric() || ch == '_' || ch == '-' {
                ch
            } else {
                '_'
            }
        })
        .collect();
    if sanitized.is_empty() {
        sanitized.push_str("tool");
    }
    truncate_ascii(&sanitized, max_len).to_string()
}

fn truncate_ascii(s: &str, max_len: usize) -> &str {
    if s.len() <= max_len {
        return s;
    }
    let mut end = max_len;
    while end > 0 && !s.is_char_boundary(end) {
        end -= 1;
    }
    &s[..end]
}

fn adapt_custom_tool_description(
    name: &str,
    raw_description: &str,
    format_definition: Option<&str>,
) -> String {
    let mut desc = if raw_description.contains(FREEFORM_NOTICE) {
        raw_description.replace(
            FREEFORM_NOTICE,
            "Pass the raw patch text in the `input` string parameter.",
        )
    } else {
        raw_description.to_string()
    };

    if let Some(grammar) = format_definition {
        if !desc.is_empty() {
            desc.push_str("\n\n");
        }
        desc.push_str("Patch grammar:\n");
        desc.push_str(grammar);
    }

    if name == "apply_patch" {
        desc.push_str(
            "\n\nKeep each `apply_patch` call focused on one file or a small cohesive edit; issue multiple `apply_patch` calls rather than one oversized monolithic patch.",
        );
    }

    desc
}

pub(crate) fn extract_custom_tool_input(raw_args: &str) -> String {
    serde_json::from_str::<Value>(raw_args)
        .ok()
        .and_then(|val| {
            val.get("input")
                .or_else(|| val.get("patch"))
                .and_then(Value::as_str)
                .map(str::to_string)
        })
        .unwrap_or_else(|| raw_args.to_string())
}
