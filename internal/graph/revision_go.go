package graph

import "path"

type revisionGoFiles struct {
	dirs       map[string][]string
	sources    []goSource
	byteCount  int
	overBudget bool
}

func collectRevisionGoFiles(entries []revisionEntry) revisionGoFiles {
	files := revisionGoFiles{dirs: map[string][]string{}}
	for _, entry := range entries {
		dir, name := path.Split(entry.file)
		if !goBuildFilename(name) {
			continue
		}
		dir = path.Clean(dir)
		// Include non-regular or excluded entries in the inventory. Their
		// absence from the delivered sources makes the package incomplete.
		files.dirs[dir] = append(files.dirs[dir], name)
	}
	return files
}

func (f *revisionGoFiles) contains(file string) bool {
	return !f.overBudget && f.dirs != nil && goBuildFilename(path.Base(file)) && f.dirs[path.Dir(file)] != nil
}

func (f *revisionGoFiles) retain(file string, data []byte) {
	f.byteCount += len(data)
	if f.byteCount > goTypeSourceBudget {
		f.overBudget, f.sources = true, nil
		return
	}
	f.sources = append(f.sources, goSource{rel: file, src: data})
}

func (f *revisionGoFiles) unseen(dir string, seen map[string]bool) bool {
	for _, name := range f.dirs[dir] {
		if !seen[name] {
			return true
		}
	}
	return false
}
