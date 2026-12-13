package validate

import (
	"encoding/json"
	"fmt"
	"io"
)

// WriteText prints §9.8's text report to w, in its order: the preconditions,
// one line per required id, the findings, the notices, then the verdict. The
// preconditions print beside every verdict, including unmeasured, so "checked"
// and "never looked" cannot read alike.
func WriteText(w io.Writer, r Result) {
	p := r.Preconditions

	// A count of imports that were never read would read as "requires nothing"
	// in the census line, the same ambiguity "required (not derived)" removes
	// one line below.
	importsText := "not read"
	if r.Derived && p.Artifact.Form == FormComponent {
		importsText = fmt.Sprintf("%d cleat functions, %d other interfaces, %d wasi",
			p.Artifact.ImportsEnv, p.Artifact.ImportsSupport, p.Artifact.ImportsWASI)
	} else if r.Derived {
		importsText = fmt.Sprintf("%d env, %d support, %d wasi",
			p.Artifact.ImportsEnv, p.Artifact.ImportsSupport, p.Artifact.ImportsWASI)
	}
	fmt.Fprintf(w, "  artefact        form=%s  abi_version=%s  sha256=%s  imports=%s\n",
		p.Artifact.Form, abiText(p.Artifact.ABIVersion), p.Artifact.SHA256, importsText)

	registrySource := "(not read)"
	switch {
	case p.Registry.Source == "embedded":
		registrySource = "(embedded)"
	case p.Registry.Source != "":
		registrySource = "(" + p.Registry.Source + ")"
	}
	fmt.Fprintf(w, "  registry        registry_version=%d  abi_version=%d  %s\n",
		p.Registry.RegistryVersion, p.Registry.ABIVersion, registrySource)

	if p.Target.Source == "" {
		fmt.Fprint(w, "  target          (not read)\n")
	} else {
		fmt.Fprintf(w, "  target          source=%s %s  registry_version=%d\n",
			p.Target.Source, p.Target.Ref, p.Target.RegistryVersion)
	}

	if p.KnownTiers.Source == "" {
		fmt.Fprint(w, "  known tiers     (not read)\n")
	} else {
		fmt.Fprintf(w, "  known tiers     source=%s (%d %s)\n",
			p.KnownTiers.Source, p.KnownTiers.Files, plural(p.KnownTiers.Files, "file", "files"))
	}

	if !r.Derived {
		// "0" would read as "requires nothing", which is a verdict; the set was
		// never derived. This is the one line where the two could read alike.
		fmt.Fprint(w, "required (not derived):\n")
	} else {
		fmt.Fprintf(w, "required (%d), one per line:\n", len(r.Required))
		for _, req := range r.Required {
			fmt.Fprintf(w, "  required  %s  kind=%s  spec=%s  role=%s\n", req.ID, req.Kind, req.Spec, req.Role)
		}
	}

	if len(r.Findings) > 0 {
		fmt.Fprint(w, "findings:\n")
		for _, f := range r.Findings {
			if f.ID == "" {
				fmt.Fprintf(w, "  FINDING %s  %s\n", f.Code, f.Detail)
			} else {
				fmt.Fprintf(w, "  FINDING %s %s  %s  %s\n", f.Code, f.ID, f.Spec, f.Detail)
			}
			for _, imp := range f.Imports {
				subject := imp.Module + "." + imp.Name
				if p.Artifact.Form == FormComponent {
					subject = componentSubject(imp)
					if imp.Name == "" {
						fmt.Fprintf(w, "    via import %s\n", subject)
						continue
					}
				}
				fmt.Fprintf(w, "    via import %s (%s)\n", subject, kindName(imp.Kind))
			}
		}
	}

	if len(r.Notices) > 0 {
		fmt.Fprint(w, "notices:\n")
		for _, n := range r.Notices {
			fmt.Fprintf(w, "  NOTICE  %s  %s\n", n.Code, n.Detail)
		}
	}

	// The reason rides in the body as well as on stderr: a reader who captures
	// stdout alone would otherwise see an unmeasured verdict with no statement
	// of what could not be established -- the "checked and never looked read
	// alike" ambiguity the preconditions remove, applied to the reason.
	if r.Unmeasured != "" {
		fmt.Fprintf(w, "UNMEASURED: %s\n", r.Unmeasured)
	}

	fmt.Fprintf(w, "verdict: %s  (exit %d)\n", r.Verdict(), r.Exit())
}

func abiText(v *int) string {
	if v == nil {
		return "unknown"
	}
	return fmt.Sprintf("%d", *v)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func kindName(k byte) string {
	switch k {
	case 0:
		return "function"
	case 1:
		return "table"
	case 2:
		return "memory"
	case 3:
		return "global"
	}
	return "unknown"
}

// The wire types. They are local to this file rather than contract.Finding,
// which has no json tags and would emit {"Code","ID",...}. Every element field
// has a tag and none has omitempty: a not-in-registry finding's empty spec must
// emit "spec": "". The tags are shown in place, because a tag written into a
// comment is exactly the defect a schema test exists to catch.

type findingWire struct {
	Code   string `json:"code"`
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Spec   string `json:"spec"`
	Detail string `json:"detail"`
}

type noticeWire struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

type artefactWire struct {
	Form       string `json:"form"`
	ABIVersion *int   `json:"abi_version"`
	SHA256     string `json:"sha256"`
}

type registryWire struct {
	RegistryVersion int    `json:"registry_version"`
	ABIVersion      int    `json:"abi_version"`
	Source          string `json:"source"`
}

type targetWire struct {
	Source          string `json:"source"`
	Ref             string `json:"ref"`
	RegistryVersion int    `json:"registry_version"`
}

// knownTiersWire carries source only: §9.8 declares no second key, and the
// file count is text-only (like the per-import detail).
type knownTiersWire struct {
	Source string `json:"source"`
}

type preconditionsWire struct {
	Artefact   artefactWire   `json:"artefact"`
	Registry   registryWire   `json:"registry"`
	Target     targetWire     `json:"target"`
	KnownTiers knownTiersWire `json:"known_tiers"`
}

type unmeasuredWire struct {
	Reason string `json:"reason"`
}

type resultWire struct {
	SchemaVersion int               `json:"schema_version"`
	Verdict       string            `json:"verdict"`
	Exit          int               `json:"exit"`
	Preconditions preconditionsWire `json:"preconditions"`
	Required      []string          `json:"required"`
	Findings      []findingWire     `json:"findings"`
	Notices       []noticeWire      `json:"notices"`
	Unmeasured    *unmeasuredWire   `json:"unmeasured,omitempty"`
}

// WriteJSON prints §9.8's declared schema as one object and nothing else.
func WriteJSON(w io.Writer, r Result) error {
	out := resultWire{
		SchemaVersion: 1,
		Verdict:       r.Verdict(),
		Exit:          r.Exit(),
		Preconditions: preconditionsWire{
			Artefact: artefactWire{
				Form:       r.Preconditions.Artifact.Form,
				ABIVersion: r.Preconditions.Artifact.ABIVersion,
				SHA256:     r.Preconditions.Artifact.SHA256,
			},
			Registry: registryWire{
				RegistryVersion: r.Preconditions.Registry.RegistryVersion,
				ABIVersion:      r.Preconditions.Registry.ABIVersion,
				Source:          r.Preconditions.Registry.Source,
			},
			Target: targetWire{
				Source:          r.Preconditions.Target.Source,
				Ref:             r.Preconditions.Target.Ref,
				RegistryVersion: r.Preconditions.Target.RegistryVersion,
			},
			KnownTiers: knownTiersWire{Source: r.Preconditions.KnownTiers.Source},
		},
		Required: make([]string, 0, len(r.Required)),
		Findings: make([]findingWire, 0, len(r.Findings)),
		Notices:  make([]noticeWire, 0, len(r.Notices)),
	}
	for _, req := range r.Required {
		out.Required = append(out.Required, req.ID)
	}
	for _, f := range r.Findings {
		out.Findings = append(out.Findings, findingWire{
			Code: f.Code, ID: f.ID, Kind: f.Kind, Spec: f.Spec, Detail: f.Detail,
		})
	}
	for _, n := range r.Notices {
		out.Notices = append(out.Notices, noticeWire(n))
	}
	if r.Unmeasured != "" {
		out.Unmeasured = &unmeasuredWire{Reason: r.Unmeasured}
	}

	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}
