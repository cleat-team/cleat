package guard

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type Milestone string

const (
	InventoryMilestone Milestone = "inventory"
	GatedMilestone     Milestone = "gated"
	workflow                     = ".github/workflows/hostcalls.yml"
	ledgerPath                   = "tests/hostcalls/known-failures.json"
)

type Universe map[ABI]map[string][]string

type Tree struct {
	Universe    Universe
	Inventory   Inventory
	Milestone   Milestone
	Tier1       []string
	Cases       map[string]CaseFile
	Calls       CallTable
	Ledger      Ledger
	bareResults map[string]bool
	root        string
	tracked     map[string]bool
	sources     map[string][]byte
}

func treeIndex(root string) (map[string]bool, Milestone, error) {
	git := func(args ...string) ([]byte, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return out, nil
	}
	prefix, err := git("rev-parse", "--show-prefix")
	if err != nil {
		return nil, "", err
	}
	if len(bytes.TrimSpace(prefix)) != 0 {
		return nil, "", fmt.Errorf("git worktree root required: %s", root)
	}
	files, err := git("ls-files", "-z")
	if err != nil {
		return nil, "", err
	}
	tracked := make(map[string]bool)
	for _, path := range bytes.Split(bytes.TrimSuffix(files, []byte{0}), []byte{0}) {
		if len(path) != 0 {
			tracked[string(path)] = true
		}
	}
	milestone := InventoryMilestone
	if tracked[workflow] {
		milestone = GatedMilestone
	}
	return tracked, milestone, nil
}

func LoadTree(root string) (Tree, error) {
	tracked, milestone, err := treeIndex(root)
	if err != nil {
		return Tree{}, err
	}
	t := Tree{root: root, tracked: tracked, Milestone: milestone, Cases: make(map[string]CaseFile)}
	imports, err := os.ReadFile(filepath.Join(root, "engine/imports.go"))
	if err != nil {
		return t, err
	}
	wit, err := os.ReadFile(filepath.Join(root, "python-sdk/wit/cleat.wit"))
	if err != nil {
		return t, err
	}
	t.bareResults = make(map[string]bool)
	t.Universe, err = extractUniverse(imports, wit, t.bareResults)
	if err != nil {
		return t, err
	}
	tiers, err := os.ReadFile(filepath.Join(root, "tiers.yaml"))
	if err != nil {
		return t, err
	}
	var roster struct {
		Tier1 struct {
			Languages []string `yaml:"languages"`
		} `yaml:"tier1"`
	}
	if err := yaml.Unmarshal(tiers, &roster); err != nil {
		return t, fmt.Errorf("tiers.yaml: %w", err)
	}
	if len(roster.Tier1.Languages) == 0 {
		return t, fmt.Errorf("tiers.yaml: tier1.languages is empty")
	}
	t.Tier1 = roster.Tier1.Languages
	const inventoryPath = "tests/hostcalls/inventory.json"
	if err := readJSON(filepath.Join(root, inventoryPath), &t.Inventory); err != nil {
		return t, err
	}
	if err := readJSON(filepath.Join(root, "tests/hostcalls/calls.json"), &t.Calls); err != nil {
		return t, err
	}
	if err := readJSON(filepath.Join(root, ledgerPath), &t.Ledger); err != nil {
		return t, err
	}
	caseDir := filepath.Join(root, "tests/hostcalls/cases")
	err = filepath.WalkDir(caseDir, func(path string, entry fs.DirEntry, err error) error {
		if path == caseDir && os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s: case file must be regular", path)
		}
		var c CaseFile
		if err := readJSON(path, &c); err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		t.Cases[filepath.ToSlash(relative)] = c
		return nil
	})
	return t, err
}

func readJSON(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := decode(data, dst); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func ExtractUniverse(imports, wit []byte) (Universe, error) {
	return extractUniverse(imports, wit, nil)
}

func extractUniverse(imports, wit []byte, bare map[string]bool) (Universe, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "engine/imports.go", imports, 0)
	if err != nil {
		return nil, err
	}
	core := make(map[string][]string)
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Export" {
			return true
		}
		name, ok := call.Args[0].(*ast.BasicLit)
		if ok && name.Kind == token.STRING {
			value, _ := strconv.Unquote(name.Value)
			core["core:"+value] = nil
		}
		return true
	})
	component, err := witFunctions(string(wit), bare)
	return Universe{Core: core, Component: component}, err
}

var (
	witComment   = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`)
	witInterface = regexp.MustCompile(`\binterface\s+[\w-]+\s*\{`)
	witFunction  = regexp.MustCompile(`(?m)^\s*(%?[\w-]+)\s*:\s*func\s*\(`)
)

// balancedBody returns the text enclosed by the leading delimiter.
func balancedBody(text string, open, close byte) (string, bool) {
	depth := 1
	for i := range len(text) {
		switch text[i] {
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return text[:i], true
			}
		}
	}
	return "", false
}

func witFunctions(source string, bare map[string]bool) (map[string][]string, error) {
	source = witComment.ReplaceAllString(source, " ")
	result := make(map[string][]string)
	for _, span := range witInterface.FindAllStringIndex(source, -1) {
		body, ok := balancedBody(source[span[1]:], '{', '}')
		if !ok {
			return nil, fmt.Errorf("cleat.wit: unclosed interface")
		}
		for _, match := range witFunction.FindAllStringSubmatchIndex(body, -1) {
			name := strings.TrimPrefix(body[match[2]:match[3]], "%")
			params, ok := balancedBody(body[match[1]:], '(', ')')
			if !ok {
				return nil, fmt.Errorf("cleat.wit: unclosed signature for %s", name)
			}
			var names []string
			depth, start := 0, 0
			for i, ch := range params + "," {
				switch ch {
				case '<', '(':
					depth++
				case '>', ')':
					depth--
				case ',':
					if depth == 0 {
						param := strings.TrimSpace(params[start:i])
						if param != "" {
							name, _, ok := strings.Cut(param, ":")
							if !ok {
								return nil, fmt.Errorf("cleat.wit: invalid parameter %q", param)
							}
							names = append(names, strings.TrimPrefix(strings.TrimSpace(name), "%"))
						}
						start = i + 1
					}
				}
			}
			id := "wit:" + name
			result[id] = names
			if bare != nil {
				tail, _, _ := strings.Cut(body[match[1]+len(params)+1:], ";")
				typeName := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(tail), "->"))
				bare[id] = typeName == "u64" || typeName == "s64"
			}
		}
	}
	return result, nil
}
