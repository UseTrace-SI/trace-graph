package graph

import (
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
)

const (
	maxGoConfigBytes  = 1 << 20
	maxNestedModBytes = 8 << 20
)

// An excluded or non-regular config still owns its directory. Report it as
// present with no content so a parent's module cannot take its place.
type goConfigReader func(name string) (data []byte, present bool, err error)

type goProject struct {
	root, digest string
	// nil when no go.work exists. An empty workspace selects no modules.
	workspace map[string]bool
	read      goConfigReader
}

func checkoutGoProject(anchor *os.Root) (goProject, error) {
	ignored, err := projectExclusions(anchor.Name())
	if err != nil {
		return goProject{}, err
	}
	return readGoProject(func(name string) ([]byte, bool, error) {
		info, err := anchor.Lstat(name)
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		if err != nil || !info.Mode().IsRegular() || ignored(name) {
			return nil, true, err
		}
		f, err := openRegularSource(anchor, name)
		if err != nil || f == nil {
			return nil, true, err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxGoConfigBytes+1))
		return data, true, err
	})
}

func readGoProject(read goConfigReader) (goProject, error) {
	p := goProject{digest: "absent", read: read}
	data, ok, err := read("go.mod")
	if err != nil {
		return p, err
	}
	if ok {
		if len(data) > maxGoConfigBytes {
			return p, fmt.Errorf("go.mod exceeds 1 MiB")
		}
		p.root = moduleFromText(data)
		p.digest = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	if goTypesEnabled {
		data, ok, err = read("go.work")
		if err != nil {
			return p, err
		}
		if ok {
			p.workspace = workspaceModules(data)
			p.digest += "-workspace"
		}
	}
	return p, nil
}

// syntaxModule is used for per-file import hints. In a workspace only
// the type pass sees enough context to identify an imported directory.
func (p goProject) syntaxModule() string {
	if p.workspace != nil {
		return ""
	}
	return p.root
}

// workspaceModules reads only use directives from a repository-root go.work.
// Names are matched against modules discovered from sources. They never
// become filenames to open, including absolute paths and external modules.
func workspaceModules(data []byte) map[string]bool {
	use := map[string]bool{}
	if len(data) > maxGoConfigBytes {
		return use
	}
	block := ""
	for raw := range strings.Lines(string(data)) {
		line := strings.TrimSpace(stripLineComment(raw))
		if line == "" {
			continue
		}
		if block != "" {
			if line == ")" {
				block = ""
				continue
			}
			if block != "use" {
				continue
			}
		} else {
			i := strings.IndexAny(line, " \t(")
			if i < 0 {
				return map[string]bool{}
			}
			directive := line[:i]
			line = strings.TrimSpace(line[i:])
			if line == "(" {
				block = directive
				continue
			}
			if directive != "use" {
				continue
			}
		}
		if strings.HasPrefix(line, `"`) {
			var err error
			line, err = strconv.Unquote(line)
			if err != nil {
				return map[string]bool{}
			}
		} else if strings.ContainsAny(line, " \t()\"") {
			return map[string]bool{}
		}
		if line == "" {
			return map[string]bool{}
		}
		dir := path.Clean(line)
		if !path.IsAbs(dir) && dir != ".." && !strings.HasPrefix(dir, "../") && !strings.ContainsAny(dir, ":\\") {
			use[dir] = true
		}
	}
	if block != "" {
		return map[string]bool{}
	}
	return use
}

// modules maps each module boundary above indexed Go files to its import
// path. Discover boundaries from the same inventory for checkouts and Git.
func (p goProject) modules(dirs map[string]bool) (map[string]string, error) {
	modules := map[string]string{}
	if p.root != "" {
		modules["."] = p.root
	}
	checked := map[string]bool{".": true}
	total := 0
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		for ; !checked[dir]; dir = path.Dir(dir) {
			checked[dir] = true
			data, present, err := p.read(path.Join(dir, "go.mod"))
			if err != nil {
				return nil, err
			}
			if !present {
				continue
			}
			total += len(data)
			if total > maxNestedModBytes {
				return nil, fmt.Errorf("nested go.mod files exceed 8 MiB")
			}
			modules[dir] = ""
			if len(data) <= maxGoConfigBytes {
				modules[dir] = moduleFromText(data)
			}
		}
	}
	// Without a workspace the repository root wins over copies. In a
	// workspace every active copy of a duplicated module is ambiguous.
	copies := map[string]int{}
	for dir, name := range modules {
		if p.workspace != nil && !p.workspace[dir] {
			modules[dir] = ""
			continue
		}
		copies[name]++
	}
	for dir, name := range modules {
		if (dir != "." || p.workspace != nil) && copies[name] > 1 {
			modules[dir] = ""
		}
	}
	return modules, nil
}

// goImportPath is the import path of a directory: the path of the nearest
// module and the rest of the way. Without a module nothing can import it.
func goImportPath(modules map[string]string, dir string) (string, bool) {
	if path.IsAbs(dir) {
		return dir, false
	}
	for at := dir; ; at = path.Dir(at) {
		module, found := modules[at]
		switch {
		case found && module == "", !found && at == ".":
			return dir, false
		case found && at == ".":
			return path.Join(module, dir), true
		case found:
			return module + strings.TrimPrefix(dir, at), true
		}
	}
}
