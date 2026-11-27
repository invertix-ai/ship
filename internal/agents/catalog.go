package agents

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/VishiATChoudhary/ship/internal/credentials"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

//go:embed catalog.yaml
var catalogYAML []byte

// Catalog is the provider-models table.
type Catalog struct {
	Providers []CatalogProvider `yaml:"providers"`
}

type CatalogProvider struct {
	ID     string         `yaml:"id"`
	Label  string         `yaml:"label"`
	Models []CatalogModel `yaml:"models"`
}

type CatalogModel struct {
	ID        string   `yaml:"id"`
	Label     string   `yaml:"label"`
	Default   bool     `yaml:"default"`
	Efforts   []string `yaml:"efforts"`
	Fast      bool     `yaml:"fast"`
	Ultrafast bool     `yaml:"ultrafast"`
}

// ParseCatalog parses a catalog YAML document.
func ParseCatalog(b []byte) (*Catalog, error) {
	var c Catalog
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	for _, p := range c.Providers {
		if _, ok := LookupHarness(p.ID); !ok {
			return nil, fmt.Errorf("catalog: unknown provider %q", p.ID)
		}
	}
	return &c, nil
}

// DefaultCatalog returns the embedded catalog.
func DefaultCatalog() *Catalog {
	c, err := ParseCatalog(catalogYAML)
	if err != nil {
		panic(err)
	}
	return c
}

func (c *Catalog) provider(id string) *CatalogProvider {
	for i := range c.Providers {
		if c.Providers[i].ID == id {
			return &c.Providers[i]
		}
	}
	return nil
}

// DefaultModel returns the default model of a provider ("" if none).
func (c *Catalog) DefaultModel(provider string) string {
	p := c.provider(provider)
	if p == nil {
		return ""
	}
	for _, m := range p.Models {
		if m.Default {
			return m.ID
		}
	}
	if len(p.Models) > 0 {
		return p.Models[0].ID
	}
	return ""
}

// Model finds a model of a provider.
func (c *Catalog) Model(provider, id string) (CatalogModel, bool) {
	if p := c.provider(provider); p != nil {
		for _, m := range p.Models {
			if m.ID == id {
				return m, true
			}
		}
	}
	return CatalogModel{}, false
}

// Validate checks the fast/speed/effort options against a model. Unknown models pass:
// the catalog lags behind the providers.
func (c *Catalog) Validate(provider, model, effort string, fast bool, speed string) error {
	m, known := c.Model(provider, model)
	if !known {
		return nil
	}
	list := func(pred func(CatalogModel) bool) string {
		var ids []string
		for _, p := range c.Providers {
			for _, x := range p.Models {
				if pred(x) && !slices.Contains(ids, x.ID) {
					ids = append(ids, x.ID)
				}
			}
		}
		return strings.Join(ids, ", ")
	}
	if (fast || speed == "fast") && !m.Fast {
		return errf(400, "fast_mode_not_supported", "%s has no fast mode; models with fast mode: %s", model,
			list(func(x CatalogModel) bool { return x.Fast }))
	}
	if speed == "ultrafast" && !m.Ultrafast {
		return errf(400, "ultrafast_not_supported", "%s has no Ultrafast; models with Ultrafast: %s", model,
			list(func(x CatalogModel) bool { return x.Ultrafast }))
	}
	if effort != "" && len(m.Efforts) > 0 && !slices.Contains(m.Efforts, effort) {
		return errf(400, "invalid_reasoning_effort", "%s accepts reasoning efforts %s", model, strings.Join(m.Efforts, ", "))
	}
	return nil
}

// ProviderModels builds the GET /provider-models response. connected (optional) lists the
// credential kinds the caller has, to fill ProviderInfo.Configured.
func (c *Catalog) ProviderModels(connected []string, proxied bool) api.ProviderModels {
	out := api.ProviderModels{Envelope: api.Envelope{OK: true, Type: "provider.models"},
		Providers: []api.ProviderInfo{}, Models: []api.ProviderModel{}}
	for _, h := range Harnesses() {
		info := api.ProviderInfo{ID: h.ID, Aliases: h.Aliases, Label: h.Label,
			Credentials: credentials.ProviderCredentials(h.ID)}
		if connected != nil {
			info.Configured = credentials.CheckProvider(h.ID, connected, proxied) == nil
		}
		out.Providers = append(out.Providers, info)
		if p := c.provider(h.ID); p != nil {
			for _, m := range p.Models {
				out.Models = append(out.Models, api.ProviderModel{Provider: h.ID, ID: m.ID, Label: m.Label,
					Default: m.Default, ReasoningEfforts: append([]string{}, m.Efforts...), FastMode: m.Fast, UltrafastMode: m.Ultrafast})
			}
		}
	}
	return out
}
