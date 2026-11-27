"""Parse the Go structs in pkg/api into a small schema model.

Only the subset of Go used by pkg/api is supported: named structs, string type aliases,
embedded structs, anonymous inline structs, pointers, slices, maps and the primitive types
string, bool, int, int64, float64, time.Time and any.
"""

from __future__ import annotations

import re
from dataclasses import dataclass, field
from pathlib import Path
from typing import Dict, List, Optional, Tuple, Union

# A type is a nested tuple: ("prim", "string"), ("ref", "Sandbox"), ("ptr", t), ("list", t), ("map", t).
GoType = Tuple


@dataclass
class Field:
    go_name: str
    json_name: str
    type: GoType
    omitempty: bool
    comment: str = ""


@dataclass
class Struct:
    name: str
    fields: List[Field] = field(default_factory=list)
    embeds: List[str] = field(default_factory=list)
    envelope_types: str = ""  # comment next to an embedded Envelope, e.g. "sandbox.list"
    doc: str = ""


@dataclass
class Alias:
    name: str
    target: GoType
    enum: List[str] = field(default_factory=list)


Decl = Union[Struct, Alias]

PRIMS = {"string", "bool", "int", "int64", "float64", "any"}

_FIELD_RE = re.compile(r"^(\w+)\s+(.+?)\s+`json:\"([^\"]*)\"`\s*(?://\s*(.*))?$")
_EMBED_RE = re.compile(r"^(\w+)\s*(?://\s*(.*))?$")


def parse_type(s: str) -> GoType:
    s = s.strip()
    if s.startswith("*"):
        return ("ptr", parse_type(s[1:]))
    if s.startswith("[]"):
        return ("list", parse_type(s[2:]))
    if s.startswith("map[string]"):
        return ("map", parse_type(s[len("map[string]"):]))
    if s == "time.Time":
        return ("prim", "time")
    if s in PRIMS:
        return ("prim", s)
    if re.fullmatch(r"\w+", s):
        return ("ref", s)
    raise ValueError(f"unsupported Go type: {s!r}")


def _strip_comment(line: str) -> str:
    # Remove a trailing // comment that is outside a backtick tag.
    idx = line.find("//")
    tick = line.find("`")
    if idx >= 0 and (tick < 0 or idx < tick):
        return line[:idx].rstrip()
    return line


def _parse_body(name: str, lines: List[str], i: int, decls: Dict[str, Decl]) -> Tuple[Struct, int]:
    """Parse struct fields starting at lines[i] until the closing brace. Returns (struct, next index)."""
    st = Struct(name=name)
    while i < len(lines):
        raw = lines[i].strip()
        i += 1
        if not raw or raw.startswith("//"):
            continue
        if raw.startswith("}"):
            return st, i
        m = re.match(r"^(\w+)\s+(\*?)struct\s*\{\s*$", raw)
        if m:
            sub_name = name + m.group(1)
            sub, i = _parse_body(sub_name, lines, i, decls)
            closing = lines[i - 1].strip()
            tm = re.search(r'`json:"([^"]*)"`', closing)
            if not tm:
                raise ValueError(f"inline struct without json tag in {name}")
            decls[sub_name] = sub
            jname, _, opts = tm.group(1).partition(",")
            t: GoType = ("ref", sub_name)
            if m.group(2):
                t = ("ptr", t)
            st.fields.append(Field(m.group(1), jname, t, "omitempty" in opts))
            continue
        fm = _FIELD_RE.match(raw)
        if fm:
            go_name, gtype, tag, comment = fm.groups()
            jname, _, opts = tag.partition(",")
            if jname == "-":
                continue
            st.fields.append(Field(go_name, jname, parse_type(gtype), "omitempty" in opts, (comment or "").strip()))
            continue
        em = _EMBED_RE.match(raw)
        if em:
            st.embeds.append(em.group(1))
            if em.group(1) == "Envelope" and em.group(2):
                st.envelope_types = em.group(2).strip()
            continue
        raise ValueError(f"cannot parse line in {name}: {raw!r}")
    raise ValueError(f"unterminated struct {name}")


def parse_files(paths: List[Path]) -> Dict[str, Decl]:
    decls: Dict[str, Decl] = {}
    enums: Dict[str, List[str]] = {}
    for p in paths:
        lines = p.read_text().splitlines()
        i = 0
        doc: List[str] = []
        while i < len(lines):
            line = lines[i]
            s = line.strip()
            i += 1
            if s.startswith("//"):
                text = s[2:].strip()
                if text.startswith("-----"):
                    doc = []  # section separator, not part of a type's doc
                elif text:
                    doc.append(text)
                continue
            m = re.match(r"^type\s+(\w+)\s+struct\s*\{\s*$", s)
            if m:
                st, i = _parse_body(m.group(1), lines, i, decls)
                st.doc = " ".join(doc)
                decls[st.name] = st
                doc = []
                continue
            m = re.match(r"^type\s+(\w+)\s+(\S+)\s*$", _strip_comment(s))
            if m:
                decls[m.group(1)] = Alias(m.group(1), parse_type(m.group(2)))
                doc = []
                continue
            # const values of a named string type: StateReady SandboxState = "ready"
            m = re.match(r'^\w+\s+(\w+)\s*=\s*"([^"]*)"', s)
            if m:
                enums.setdefault(m.group(1), []).append(m.group(2))
            doc = []
    for name, vals in enums.items():
        d = decls.get(name)
        if isinstance(d, Alias):
            d.enum = vals
    return decls


def all_fields(decls: Dict[str, Decl], st: Struct) -> List[Field]:
    """Fields of a struct with embedded structs flattened in declaration order (embeds first)."""
    out: List[Field] = []
    for e in st.embeds:
        emb = decls[e]
        assert isinstance(emb, Struct), e
        out.extend(all_fields(decls, emb))
    out.extend(st.fields)
    return out


def resolve_alias(decls: Dict[str, Decl], t: GoType) -> GoType:
    if t[0] == "ref":
        d = decls.get(t[1])
        if isinstance(d, Alias):
            return d.target
    return t


def snake(name: str) -> str:
    s = re.sub(r"([A-Z]+)([A-Z][a-z])", r"\1_\2", name)
    s = re.sub(r"([a-z0-9])([A-Z])", r"\1_\2", s)
    return s.lower()


def load(repo: Path) -> Dict[str, Decl]:
    files = sorted((repo / "pkg" / "api").glob("*.go"))
    files = [f for f in files if not f.name.endswith("_test.go")]
    return parse_files(files)


def lookup(decls: Dict[str, Decl], name: str) -> Optional[Decl]:
    return decls.get(name)
