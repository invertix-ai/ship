#!/usr/bin/env python3
"""Generate docs/llms.txt (index) and docs/llms-full.txt (every page) for agents.

Pages are the Markdown files in docs/ (except docs/internal) plus a few READMEs that are
copied into docs/ so shipd can serve them at /docs/<name>.md. Run from the repo root.
"""
import pathlib
import shutil

ROOT = pathlib.Path(__file__).resolve().parent.parent
DOCS = ROOT / "docs"
COPIES = {  # served name -> source
    "self-hosting.md": "deploy/README.md",
    "architecture.md": "ARCHITECTURE.md",
    "integrated-agents.md": "internal/agents/README.md",
    "guest-agent.md": "internal/guest/README.md",
    "sandbox-image.md": "images/sandbox/README.md",
}
ORDER = ["agent-prompt.md", "status.md", "cli.md", "mcp.md", "sdks.md", "self-hosting.md", "multi-node.md", "abuse.md",
         "architecture.md", "integrated-agents.md", "guest-agent.md", "sandbox-image.md",
         "research/bare-metal.md"]


def summary(text):
    title, para = "", []
    for line in text.splitlines():
        if not title and line.startswith("# "):
            title = line[2:].strip()
            continue
        if title:
            if line.strip() == "":
                if para:
                    break
                continue
            if line.startswith(("#", "|", "```", "*", "-")):
                if para:
                    break
                continue
            para.append(line.strip())
    return title, " ".join(para)[:300]


def main():
    for dst, src in COPIES.items():
        shutil.copyfile(ROOT / src, DOCS / dst)
    pages = [p for p in DOCS.rglob("*.md") if "internal" not in p.relative_to(DOCS).parts]
    rank = {n: i for i, n in enumerate(ORDER)}
    pages.sort(key=lambda p: (rank.get(str(p.relative_to(DOCS)), 99), str(p)))
    index = [
        "# Ship",
        "",
        "> Ship is open-source sandboxes for AI agents: full Ubuntu 24.04 KVM microVMs with root, "
        "Docker, SSH and a desktop, that stop, resume (memory kept for 10 min), fork and save as "
        "templates. Drive it with the `ship` CLI (`--json` when piped), `ship mcp` (MCP tools), the "
        "Python and TypeScript SDKs, or the REST API at <server>/api/v1 (OpenAPI: api/openapi.yaml).",
        "",
        "Every page is plain Markdown at <server>/docs/<page>.md. Start with the agent prompt.",
        "",
        "## Pages",
        "",
    ]
    full = []
    for p in pages:
        rel = p.relative_to(DOCS).as_posix()
        text = p.read_text(encoding="utf-8")
        title, para = summary(text)
        index.append(f"- [{title or rel}](/docs/{rel}): {para}")
        full.append(f"\n\n<!-- page: /docs/{rel} -->\n\n{text}")
    index += ["", "## Optional", "", "- [Full docs in one file](/docs/llms-full.txt)", ""]
    (DOCS / "llms.txt").write_text("\n".join(index), encoding="utf-8")
    (DOCS / "llms-full.txt").write_text("".join(full).lstrip(), encoding="utf-8")
    print(f"wrote docs/llms.txt with {len(pages)} pages")


if __name__ == "__main__":
    main()
