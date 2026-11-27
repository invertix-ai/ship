package mcp

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type DocsSearchIn struct {
	Query string `json:"query" jsonschema:"what you want to know, e.g. 'expose a port publicly' or 'fork flags'"`
	Limit int    `json:"limit,omitempty" jsonschema:"max results. Default 8"`
}

type DocHit struct {
	Title   string `json:"title"`
	Page    string `json:"page" jsonschema:"pass to docs_read"`
	Summary string `json:"summary,omitempty"`
	Score   int    `json:"score"`
}

type DocsSearchOut struct {
	Results []DocHit `json:"results"`
}

type DocsReadIn struct {
	Page   string `json:"page" jsonschema:"page path from docs_search, e.g. cli or api/sandboxes"`
	Offset int    `json:"offset,omitempty" jsonschema:"character offset to continue a long page"`
}

type DocsReadOut struct {
	Page       string `json:"page"`
	Content    string `json:"content"`
	NextOffset int    `json:"nextOffset,omitempty" jsonschema:"set when the page continues: call again with this offset"`
}

const maxDocChars = 60 * 1024

// linkRe matches llms.txt entries: "- [Title](url): summary".
var linkRe = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)\s*:?\s*(.*)`)

// docPage turns a link from llms.txt into the page name DocsPage accepts.
func docPage(link string) string {
	if u, err := url.Parse(link); err == nil && u.Path != "" {
		link = u.Path
	}
	link = strings.TrimPrefix(link, "/")
	link = strings.TrimPrefix(link, "docs/")
	return strings.TrimSuffix(link, ".md")
}

// searchIndex scores every entry of an llms.txt index against the query terms.
func searchIndex(index, query string, limit int) []DocHit {
	terms := strings.Fields(strings.ToLower(query))
	var hits []DocHit
	section := ""
	for _, line := range strings.Split(index, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "#") {
			section = strings.ToLower(strings.TrimLeft(trim, "# "))
			continue
		}
		m := linkRe.FindStringSubmatch(trim)
		if m == nil {
			continue
		}
		title, page, summary := m[1], docPage(m[2]), m[3]
		lt, lp, ls := strings.ToLower(title), strings.ToLower(page), strings.ToLower(summary)
		score := 0
		for _, t := range terms {
			if strings.Contains(lt, t) {
				score += 5
			}
			if strings.Contains(lp, t) {
				score += 3
			}
			if strings.Contains(ls, t) {
				score += 2
			}
			if strings.Contains(section, t) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, DocHit{Title: title, Page: page, Summary: summary, Score: score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

func (t *tools) addDocsTools(s *sdk.Server) {
	ro := &sdk.ToolAnnotations{ReadOnlyHint: true}
	sdk.AddTool(s, &sdk.Tool{Name: "docs_search", Description: "Search the Ship documentation (CLI, REST API, SDKs, MCP, networking, snapshots, agents). Returns matching pages; read one with docs_read.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in DocsSearchIn) (*sdk.CallToolResult, DocsSearchOut, error) {
			if strings.TrimSpace(in.Query) == "" {
				return nil, DocsSearchOut{}, errors.New("query is required")
			}
			idx, err := t.c.DocsIndex(ctx)
			if err != nil {
				return nil, DocsSearchOut{}, toolError(err)
			}
			limit := in.Limit
			if limit <= 0 {
				limit = 8
			}
			hits := searchIndex(idx, in.Query, limit)
			if hits == nil {
				hits = []DocHit{}
			}
			return nil, DocsSearchOut{Results: hits}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "docs_read", Description: "Read one page of the Ship documentation as markdown. Long pages come in parts: pass nextOffset to continue.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in DocsReadIn) (*sdk.CallToolResult, DocsReadOut, error) {
			page := docPage(in.Page)
			if page == "" {
				return nil, DocsReadOut{}, errors.New("page is required")
			}
			text, err := t.c.DocsPage(ctx, page)
			if err != nil {
				return nil, DocsReadOut{}, toolError(err)
			}
			out := DocsReadOut{Page: page}
			if in.Offset > 0 && in.Offset < len(text) {
				text = text[in.Offset:]
			} else if in.Offset >= len(text) && in.Offset > 0 {
				text = ""
			}
			if len(text) > maxDocChars {
				out.NextOffset = in.Offset + maxDocChars
				text = text[:maxDocChars]
			}
			out.Content = text
			return nil, out, nil
		})
}
