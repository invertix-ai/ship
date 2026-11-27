#!/usr/bin/env python3
"""Generate api/openapi.yaml, the Python models and the TypeScript types from pkg/api.

Usage (from the repo root):  python3 sdk/tools/gen.py
Standard library only.
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path
from typing import Any, Dict, List

HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
sys.path.insert(0, str(HERE))

import goschema as gs  # noqa: E402
from endpoints import ENDPOINTS, EP, EXTRA_SCHEMAS  # noqa: E402

VERSION = "0.1.0"

# Response types that are only ever returned as NDJSON lines or are helpers, still emitted.
SKIP_STRUCTS = {"Envelope"}

# --------------------------------------------------------------------------- YAML


_PLAIN = re.compile(r"^[A-Za-z_/][A-Za-z0-9_./ -]*$")
_RESERVED = {"true", "false", "null", "yes", "no", "on", "off", "y", "n", "~"}


def _scalar(v: Any) -> str:
    if v is None:
        return "null"
    if isinstance(v, bool):
        return "true" if v else "false"
    if isinstance(v, (int, float)):
        return json.dumps(v)
    s = str(v)
    if s and _PLAIN.match(s) and s.lower() not in _RESERVED and not s.endswith(" ") and ": " not in s:
        return s
    return json.dumps(s)


def to_yaml(v: Any, indent: int = 0) -> str:
    pad = "  " * indent
    if isinstance(v, dict):
        if not v:
            return pad + "{}\n"
        out = []
        for k, val in v.items():
            key = _scalar(str(k))
            if isinstance(val, (dict, list)) and val:
                out.append(f"{pad}{key}:\n{to_yaml(val, indent + 1)}")
            else:
                out.append(f"{pad}{key}: {_inline(val)}\n")
        return "".join(out)
    if isinstance(v, list):
        if not v:
            return pad + "[]\n"
        out = []
        for item in v:
            if isinstance(item, (dict, list)) and item:
                body = to_yaml(item, indent + 1)
                out.append(f"{pad}- {body.lstrip()}")
            else:
                out.append(f"{pad}- {_inline(item)}\n")
        return "".join(out)
    return pad + _scalar(v) + "\n"


def _inline(v: Any) -> str:
    if isinstance(v, dict):
        return "{}"
    if isinstance(v, list):
        return "[]"
    return _scalar(v)


# --------------------------------------------------------------------------- JSON Schema


def schema_for(decls, t) -> Dict[str, Any]:
    t = gs.resolve_alias(decls, t) if t[0] == "ref" and isinstance(decls.get(t[1]), gs.Alias) else t
    kind = t[0]
    if kind == "prim":
        p = t[1]
        if p == "string":
            return {"type": "string"}
        if p == "bool":
            return {"type": "boolean"}
        if p in ("int", "int64"):
            return {"type": "integer"}
        if p == "float64":
            return {"type": "number"}
        if p == "time":
            return {"type": "string", "format": "date-time"}
        return {}
    if kind == "ref":
        return {"$ref": f"#/components/schemas/{t[1]}"}
    if kind == "ptr":
        inner = schema_for(decls, t[1])
        if "$ref" in inner:
            return {"oneOf": [inner, {"type": "null"}]}
        if "type" in inner:
            inner = dict(inner)
            inner["type"] = [inner["type"], "null"]
            return inner
        return inner
    if kind == "list":
        return {"type": "array", "items": schema_for(decls, t[1])}
    if kind == "map":
        return {"type": "object", "additionalProperties": schema_for(decls, t[1])}
    raise ValueError(t)


def struct_schema(decls, st: gs.Struct) -> Dict[str, Any]:
    props: Dict[str, Any] = {}
    required: List[str] = []
    for f in gs.all_fields(decls, st):
        s = schema_for(decls, f.type)
        if f.comment:
            if "$ref" in s:
                s = {"allOf": [s], "description": f.comment}
            else:
                s = dict(s, description=f.comment)
        props[f.json_name] = s
        if not f.omitempty:
            required.append(f.json_name)
    out: Dict[str, Any] = {"type": "object"}
    desc = st.doc
    if st.envelope_types:
        desc = (desc + " " if desc else "") + f"Envelope type: {st.envelope_types}."
    if desc:
        out["description"] = desc
    out["properties"] = props
    if required:
        out["required"] = required
    return out


def openapi(decls) -> Dict[str, Any]:
    schemas: Dict[str, Any] = {}
    for name in sorted(decls):
        d = decls[name]
        if isinstance(d, gs.Alias):
            s = schema_for(decls, d.target)
            if d.enum:
                s = dict(s, enum=d.enum)
            schemas[name] = s
        elif name not in SKIP_STRUCTS or name == "Envelope":
            schemas[name] = struct_schema(decls, d)

    schemas.update(EXTRA_SCHEMAS)
    paths: Dict[str, Any] = {}
    tags = []
    for ep in ENDPOINTS:
        if ep.tag not in tags:
            tags.append(ep.tag)
        for ref in (ep.request, ep.response):
            if ref and ref not in decls and ref not in EXTRA_SCHEMAS:
                raise SystemExit(f"{ep.op}: unknown type {ref}")
        item = paths.setdefault(ep.path, {})
        item[ep.method.lower()] = operation(ep)

    return {
        "openapi": "3.1.0",
        "info": {
            "title": "Ship API",
            "version": VERSION,
            "description": (
                "REST API of Ship, an open-source agent sandbox platform. Every JSON response is an "
                "object with `ok` and `type` fields. Errors use the ErrorBody schema. Lists are cursor "
                "paginated with `pageInfo`. Generated from pkg/api by sdk/tools/gen.py."
            ),
            "license": {"name": "Apache-2.0", "identifier": "Apache-2.0"},
        },
        "servers": [
            {"url": "{origin}/api/v1", "variables": {"origin": {"default": "http://localhost:8080"}}},
        ],
        "security": [{"bearerAuth": []}],
        "tags": [{"name": t, "description": TAG_DOCS.get(t, t)} for t in tags],
        "paths": paths,
        "components": {
            "securitySchemes": {
                "bearerAuth": {"type": "http", "scheme": "bearer", "description": "API key (ship_...) or session token"},
            },
            "parameters": {
                "IdempotencyKey": {
                    "name": "Idempotency-Key", "in": "header", "required": False,
                    "description": ("Makes the request safe to retry (kept 24 h per org and user). Same key and body: the stored response "
                                    "is replayed with Idempotent-Replayed: true. Different body: 422 idempotency_key_reused. "
                                    "Still running: 409 idempotency_in_progress. 5xx and 429 are not stored."),
                    "schema": {"type": "string", "maxLength": 255},
                },
                "ConfirmDelete": {
                    "name": "X-Ship-Confirm-Delete", "in": "header", "required": True,
                    "description": "Must equal the sandbox id (or the name used in the path). Missing: 428 confirmation_required.",
                    "schema": {"type": "string"},
                },
                "Org": {
                    "name": "X-Ship-Org", "in": "header", "required": False,
                    "description": "Act for this organization (id or name; personal = your account) without changing the active org.",
                    "schema": {"type": "string"},
                },
            },
            "responses": {
                "Error": {
                    "description": "Error",
                    "headers": {"Retry-After": {"schema": {"type": "integer"}, "description": "Seconds to wait (429, 503)"}},
                    "content": {"application/json": {"schema": {"$ref": "#/components/schemas/ErrorBody"}}},
                },
            },
            "schemas": schemas,
        },
    }


TAG_DOCS = {
    "meta": "Health and caller information",
    "auth": "Password login, signup and agent self-signup",
    "account": "The caller, limits, usage and data retention",
    "orgs": "Organizations, members and invites",
    "sandboxes": "Create, list, update, stop, resume, fork and delete sandboxes",
    "commands": "Run commands, attach to detached commands, history and processes",
    "files": "Read, write, list, search and move files inside a sandbox",
    "access": "Public URLs, desktop, SSH and network policy",
    "agents": "Integrated coding agents: prompts, events, conversations, steering",
    "ai": "AI proxy settings and usage",
    "snapshots": "Automatic snapshots",
    "saved-snapshots": "Named snapshots to start sandboxes from, and share codes",
    "environments": "Variables, secret files, repositories and setup scripts for new sandboxes",
    "credentials": "AI credential profiles, keys, accounts and custom APIs",
    "api-keys": "Scoped API keys",
    "webhooks": "Webhooks (signed with Ship-Signature: t=<unix>,v1=<hex HMAC-SHA256 of \"<t>.<body>\">)",
    "telemetry": "OpenTelemetry export",
}


def _param_names(path: str) -> List[str]:
    return re.findall(r"\{(\w+)\}", path)


def operation(ep: EP) -> Dict[str, Any]:
    op: Dict[str, Any] = {"operationId": ep.op, "tags": [ep.tag], "summary": ep.summary}
    params: List[Any] = []
    for p in _param_names(ep.path):
        schema = {"type": "integer"} if p in ("processId", "port") else {"type": "string"}
        params.append({"name": p, "in": "path", "required": True, "schema": schema})
    for q in ep.query:
        schema: Dict[str, Any] = {"type": q.type}
        entry: Dict[str, Any] = {"name": q.name, "in": q.location}
        if q.repeat:
            schema = {"type": "array", "items": {"type": q.type}}
            entry["explode"] = True
        entry["schema"] = schema
        if q.desc:
            entry["description"] = q.desc
        params.append(entry)
    if "idem" in ep.flags:
        params.append({"$ref": "#/components/parameters/IdempotencyKey"})
    if "confirm" in ep.flags:
        params.append({"$ref": "#/components/parameters/ConfirmDelete"})
    params.append({"$ref": "#/components/parameters/Org"})
    op["parameters"] = params
    if "binary_body" in ep.flags:
        op["requestBody"] = {"required": True, "content": {"application/octet-stream": {"schema": {"type": "string", "contentMediaType": "application/octet-stream"}}}}
    if ep.request:
        op["requestBody"] = {
            "required": True,
            "content": {"application/json": {"schema": {"$ref": f"#/components/schemas/{ep.request}"}}},
        }
    code = "201" if "created" in ep.flags else "202" if "accepted" in ep.flags else "200"
    content: Dict[str, Any] = {}
    ref = {"$ref": f"#/components/schemas/{ep.response}"} if ep.response else None
    if "binary" in ep.flags:
        mime = "image/png" if "screenshot" in ep.path else "application/octet-stream"
        content[mime] = {"schema": {"type": "string", "contentMediaType": mime}}
    elif "ndjson_only" in ep.flags:
        content["application/x-ndjson"] = {"schema": ref}
        op["description"] = "Answers application/x-ndjson: one JSON CommandStreamEvent per line until an exit or error event."
    else:
        content["application/json"] = {"schema": ref}
        if "ndjson" in ep.flags:
            content["application/x-ndjson"] = {"schema": {"$ref": "#/components/schemas/CommandStreamEvent"}}
            op["description"] = ("Sync by default (timeoutSeconds default 30, max 600). With detached=true answers DetachedCommand at once. "
                                 "With stream=true answers application/x-ndjson: one CommandStreamEvent per line until exit.")
        if "ndjson_events" in ep.flags:
            content["application/x-ndjson"] = {"schema": {"$ref": "#/components/schemas/Event"}}
            op["description"] = "With follow=1 answers application/x-ndjson: one Event per line as they happen, never ending; a heartbeat event every 15 s."
    op["responses"] = {
        code: {"description": "OK", "content": content},
        "4XX": {"$ref": "#/components/responses/Error"},
        "5XX": {"$ref": "#/components/responses/Error"},
    }
    if "public" in ep.flags:
        op["security"] = []
    return op


# --------------------------------------------------------------------------- Python models


def py_type(decls, t) -> str:
    t = gs.resolve_alias(decls, t)
    k = t[0]
    if k == "prim":
        return {"string": "str", "bool": "bool", "int": "int", "int64": "int", "float64": "float",
                "time": "Optional[datetime]", "any": "Any"}[t[1]]
    if k == "ref":
        return f'"{t[1]}"'
    if k == "ptr":
        inner = py_type(decls, t[1])
        return inner if inner.startswith("Optional[") else f"Optional[{inner}]"
    if k == "list":
        return f"List[{py_type(decls, t[1])}]"
    if k == "map":
        return f"Dict[str, {py_type(decls, t[1])}]"
    raise ValueError(t)


def py_default(decls, t) -> str:
    t = gs.resolve_alias(decls, t)
    k = t[0]
    if k == "prim":
        return {"string": '""', "bool": "False", "int": "0", "int64": "0", "float64": "0.0", "time": "None", "any": "None"}[t[1]]
    if k == "ptr":
        return "None"
    if k == "list":
        return "field(default_factory=list)"
    if k == "map":
        return "field(default_factory=dict)"
    if k == "ref":
        return "None"
    raise ValueError(t)


def py_conv(decls, t, expr: str) -> str:
    """Expression converting JSON value `expr` to the Python type."""
    t = gs.resolve_alias(decls, t)
    k = t[0]
    if k == "prim":
        if t[1] == "time":
            return f"_dt({expr})"
        return expr
    if k == "ref":
        return f"_obj({t[1]}, {expr})"
    if k == "ptr":
        inner = py_conv(decls, t[1], expr)
        return inner if inner == expr or inner.startswith(("_dt(", "_obj(")) else f"(None if {expr} is None else {inner})"
    if k == "list":
        inner = py_conv(decls, t[1], "x")
        return f"[{inner} for x in ({expr} or [])]" if inner != "x" else f"list({expr} or [])"
    if k == "map":
        inner = py_conv(decls, t[1], "v")
        return f"{{k: {inner} for k, v in ({expr} or {{}}).items()}}" if inner != "v" else f"dict({expr} or {{}})"
    raise ValueError(t)


PY_KEYWORDS = {"from", "import", "class", "def", "global", "pass", "return", "lambda", "in", "is", "not", "or", "and"}


def py_models(decls) -> str:
    out = [
        '"""Typed models for Ship API objects. Generated by sdk/tools/gen.py from pkg/api: do not edit."""',
        "",
        "from __future__ import annotations",
        "",
        "from dataclasses import dataclass, field",
        "from datetime import datetime",
        "from typing import Any, Dict, List, Optional",
        "",
        "from ._base import Model, _dt, _nz, _obj",
        "",
        "__all__ = [",
    ]
    names = [n for n in sorted(decls) if isinstance(decls[n], gs.Struct) and n != "Envelope"]
    out += [f'    "{n}",' for n in names]
    out += ["]", ""]
    for name in names:
        st = decls[name]
        fields = gs.all_fields(decls, st)
        out.append("")
        out.append("@dataclass(repr=False)")
        out.append(f"class {name}(Model):")
        doc = st.doc or f"The {name} object."
        if st.envelope_types:
            doc += f" Envelope type: {st.envelope_types}."
        out.append(f'    """{doc.replace(chr(34) * 3, "")}"""')
        out.append("")
        mapping = []
        seen = set()
        for f in fields:
            attr = gs.snake(f.json_name)
            if attr in PY_KEYWORDS:
                attr += "_"
            if attr in seen:
                continue
            seen.add(attr)
            mapping.append((f, attr))
            out.append(f"    {attr}: {py_type(decls, f.type)} = {py_default(decls, f.type)}")
        out.append("")
        out.append("    @classmethod")
        out.append(f"    def from_dict(cls, d: Dict[str, Any]) -> \"{name}\":")
        out.append("        g = d.get")
        out.append("        return cls(")
        for f, attr in mapping:
            expr = f'g("{f.json_name}")'
            t = gs.resolve_alias(decls, f.type)
            if t[0] == "prim" and t[1] in ZERO:
                conv = f"_nz({expr}, {ZERO[t[1]]})"  # null or missing -> zero value
            else:
                conv = py_conv(decls, f.type, expr)
            out.append(f"            {attr}={conv},")
        out.append("            raw=d,")
        out.append("        )")
    return "\n".join(out) + "\n"


ZERO = {"string": '""', "bool": "False", "int": "0", "int64": "0", "float64": "0.0"}


# --------------------------------------------------------------------------- TypeScript types


def ts_type(decls, t) -> str:
    alias = t[0] == "ref" and isinstance(decls.get(t[1]), gs.Alias)
    if alias:
        return t[1]
    k = t[0]
    if k == "prim":
        return {"string": "string", "bool": "boolean", "int": "number", "int64": "number", "float64": "number",
                "time": "string", "any": "unknown"}[t[1]]
    if k == "ref":
        return t[1]
    if k == "ptr":
        return f"{ts_type(decls, t[1])} | null"
    if k == "list":
        inner = ts_type(decls, t[1])
        return f"({inner})[]" if "|" in inner else f"{inner}[]"
    if k == "map":
        return f"Record<string, {ts_type(decls, t[1])}>"
    raise ValueError(t)


def ts_types(decls) -> str:
    out = ["// Ship API object types. Generated by sdk/tools/gen.py from pkg/api: do not edit.", ""]
    for name in sorted(decls):
        d = decls[name]
        if isinstance(d, gs.Alias):
            if d.enum:
                out.append(f"export type {name} = " + " | ".join(json.dumps(v) for v in d.enum) + ";")
            else:
                out.append(f"export type {name} = {ts_type(decls, d.target)};")
            out.append("")
    for name in sorted(decls):
        d = decls[name]
        if not isinstance(d, gs.Struct):
            continue
        doc = d.doc
        if d.envelope_types:
            doc = (doc + " " if doc else "") + f"Envelope type: {d.envelope_types}."
        if doc:
            out.append(f"/** {doc} */")
        out.append(f"export interface {name} {{")
        for f in gs.all_fields(decls, d):
            opt = "?" if f.omitempty else ""
            if f.comment:
                out.append(f"  /** {f.comment} */")
            out.append(f"  {f.json_name}{opt}: {ts_type(decls, f.type)};")
        out.append("}")
        out.append("")
    return "\n".join(out)


def main() -> None:
    decls = gs.load(REPO)
    spec = openapi(decls)
    header = "# Ship REST API. Generated by sdk/tools/gen.py from pkg/api and sdk/tools/endpoints.py: do not edit.\n"
    (REPO / "api").mkdir(exist_ok=True)
    (REPO / "api" / "openapi.yaml").write_text(header + to_yaml(spec))
    py = REPO / "sdk" / "python" / "src" / "ship_sdk" / "models.py"
    py.parent.mkdir(parents=True, exist_ok=True)
    py.write_text(py_models(decls))
    ts = REPO / "sdk" / "typescript" / "src" / "types.ts"
    ts.parent.mkdir(parents=True, exist_ok=True)
    ts.write_text(ts_types(decls))
    print(f"generated {len(spec['paths'])} paths, {len(spec['components']['schemas'])} schemas")


if __name__ == "__main__":
    main()
