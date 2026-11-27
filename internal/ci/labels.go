package ci

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// LabelSpec is what a job's runs-on labels ask for.
type LabelSpec struct {
	Label string // the ship label that matched, e.g. "ship-large/from=ci-base"
	Size  string // small | default | large | xlarge
	From  string // saved snapshot name
	Debug bool   // keep the sandbox after a failure
}

var sizes = map[string]string{"": api.TypeDefault, "small": api.TypeSmall, "default": api.TypeDefault,
	"large": api.TypeLarge, "xlarge": api.TypeXLarge}

var snapName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ParseLabels reads a job's labels. ours is false when no label is for Ship (the job is not
// ours to run). A label for Ship that Ship cannot honor returns an error (refuse the job).
//
// Accepted: "ship", "ship-<size>", with options after "/" ("ship-large/from=ci-base/debug"),
// plus separate labels "ship-from-<snapshot>" and "ship-debug". Other labels such as
// "self-hosted" or "linux" are ignored.
func ParseLabels(labels []string) (spec LabelSpec, ours bool, err error) {
	spec.Size = api.TypeDefault
	var extra []string
	for _, l := range labels {
		l = strings.TrimSpace(l)
		low := strings.ToLower(l)
		switch {
		case strings.HasPrefix(low, "ship-from-"):
			ours = true
			extra = append(extra, "from="+l[len("ship-from-"):])
			continue
		case low == "ship-debug":
			ours = true
			extra = append(extra, "debug")
			continue
		case low != "ship" && !strings.HasPrefix(low, "ship-") && !strings.HasPrefix(low, "ship/"):
			continue
		}
		if spec.Label != "" {
			return spec, true, fmt.Errorf("label %q: a job can use one ship label", l)
		}
		ours = true
		spec.Label = l
		parts := strings.Split(l, "/")
		base := strings.ToLower(parts[0])
		sz, ok := sizes[strings.TrimPrefix(strings.TrimPrefix(base, "ship"), "-")]
		if !ok {
			return spec, true, fmt.Errorf("unknown label %q: use ship, ship-small, ship-large or ship-xlarge", l)
		}
		spec.Size = sz
		extra = append(extra, parts[1:]...)
	}
	if !ours {
		return spec, false, nil
	}
	if spec.Label == "" {
		spec.Label = "ship"
	}
	for _, o := range extra {
		switch {
		case o == "debug":
			spec.Debug = true
		case o == "kvm": // every sandbox has /dev/kvm
		case strings.HasPrefix(o, "from="):
			name := strings.TrimPrefix(o, "from=")
			if !snapName.MatchString(name) {
				return spec, true, fmt.Errorf("label option %q: bad snapshot name", o)
			}
			spec.From = name
		default:
			return spec, true, fmt.Errorf("unknown label option %q", o)
		}
	}
	return spec, true, nil
}
