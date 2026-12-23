package graph

import (
	"path"
	"regexp"
	"strings"
)

// IsJSTestFile recognizes the JavaScript and TypeScript test suffixes used
// for review evidence. It does not read a runner's configuration.
func IsJSTestFile(file string) bool {
	ext := path.Ext(file)
	switch ext {
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts":
		name := strings.TrimSuffix(path.Base(file), ext)
		return strings.HasSuffix(name, ".test") || strings.HasSuffix(name, ".spec")
	}
	return false
}

// IsPythonTestFile recognizes the file names pytest and Django collect
// without configuration.
func IsPythonTestFile(file string) bool {
	name, ok := strings.CutSuffix(path.Base(file), ".py")
	return ok && (strings.HasPrefix(name, "test_") || strings.HasSuffix(name, "_test") || name == "tests")
}

// IsTestCode reports a path that holds tests or their helpers, as opposed to
// the code they test.
func IsTestCode(file string) bool {
	if strings.HasSuffix(file, "_test.go") || strings.HasSuffix(file, "_test.rs") || IsJSTestFile(file) || IsPythonTestFile(file) || path.Base(file) == "conftest.py" {
		return true
	}
	for _, segment := range strings.Split(path.Dir(file), "/") {
		switch strings.ToLower(segment) {
		case "test", "tests", "__tests__", "spec", "testdata":
			return true
		}
	}
	return false
}

// Go runs TestXxx, FuzzXxx (with its seed corpus) and ExampleXxx functions,
// where Xxx does not start with a lower-case letter. Benchmarks run only on
// request.
var (
	goTestName      = regexp.MustCompile(`^(Test|Fuzz|Example)($|[^a-z])`)
	goTestSignature = regexp.MustCompile(`\((\w+ )?\*\w+\.(T|F)\)$`)
	goSuiteMethod   = regexp.MustCompile(`^func \([^)]*\) Test\w*\(\)$`)
)

// testRunner names the runner that executes a declaration as a test, or "".
// Only naming and registration rules that hold without configuration count.
func (g *codeGraph) testRunner(s *graphSymbol) string {
	switch {
	case s.Kind == "test":
		if suite, ok := jsTestSuite(s.Name); ok && !suite {
			return "javascript"
		}
	case strings.HasSuffix(s.File, "_test.go"):
		switch {
		case s.Kind == "func" && s.Name != "TestMain" && goTestName.MatchString(s.Name) &&
			(strings.HasPrefix(s.Name, "Example") || goTestSignature.MatchString(s.Signature)):
			return "go"
		case s.Kind == "method" && goSuiteMethod.MatchString(s.Signature):
			return "go" // a testify suite runs its Test methods
		}
	case strings.HasSuffix(s.File, ".py") && s.Kind == "func" && strings.HasPrefix(s.Name, "test"):
		switch class := s.container; {
		case class == lexLocalContainer:
		case class == "":
			if IsPythonTestFile(s.File) {
				return "pytest"
			}
		case IsPythonTestFile(s.File) && strings.HasPrefix(class, "Test"), g.isTestCase(s.File, class, 0):
			return "pytest"
		}
	}
	return ""
}

// isTestCase follows a Python class to a base named ...TestCase.
func (g *codeGraph) isTestCase(file, class string, hops int) bool {
	if hops > 8 {
		return false
	}
	for _, base := range g.bases[file+"\x00"+class] {
		if strings.HasSuffix(base.name, "TestCase") {
			return true
		}
		if at := g.symbols[base.id]; at != nil && g.isTestCase(at.File, at.Name, hops+1) {
			return true
		}
	}
	return false
}

// jsTest is a test or suite with the titles a report shows for it.
type jsTest struct {
	line   int
	runner string
	// titles are the suites' and the test's own, outermost first. known is
	// false when one of them is not a literal, and pattern is set when one
	// has placeholders.
	titles         []string
	known, pattern bool
}

// jsTestSuite reports whether a registration's API name opens a suite.
func jsTestSuite(name string) (suite, ok bool) {
	switch name {
	case "test", "it", "specify":
		return false, true
	case "describe", "suite", "context":
		return true, true
	}
	return false, false
}

// pairedTestFile reports a test file named after a source file, such as
// retry_test.go, test_retry.py, retry.test.ts or __tests__/retry.ts.
func pairedTestFile(source, test string) bool {
	if relationLanguage(source) != relationLanguage(test) && (relationLanguage(source) == "python") != (relationLanguage(test) == "python") {
		return false
	}
	name := strings.TrimSuffix(path.Base(source), path.Ext(source))
	base := strings.TrimSuffix(path.Base(test), path.Ext(test))
	switch {
	case strings.HasSuffix(source, ".go"):
		return path.Dir(source) == path.Dir(test) && test == strings.TrimSuffix(source, ".go")+"_test.go"
	case strings.HasSuffix(source, ".py"):
		return strings.HasSuffix(test, ".py") && (base == "test_"+name || base == name+"_test")
	case IsJSTestFile(test):
		return strings.TrimSuffix(strings.TrimSuffix(base, ".test"), ".spec") == name
	}
	return relationLanguage(test) != "" && relationLanguage(source) != "" && path.Base(path.Dir(test)) == "__tests__" && base == name
}
