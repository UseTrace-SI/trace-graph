package cli

import (
	"sort"

	"example.com/closures/companions"
)

// Command is a minimal command with a run callback, like cobra's RunE.
type Command struct {
	RunE func(args []string) error
}

func companionsCommand() *Command {
	return &Command{RunE: func(args []string) error {
		companions.Refresh(".")
		return nil
	}}
}

func connectCommand() *Command {
	cmd := &Command{}
	cmd.RunE = func(args []string) error {
		report := companions.Refresh(".")
		_ = report
		return nil
	}
	return cmd
}

func daemonCommand() {
	go func() {
		companions.Refresh(".")
	}()
}

func importCommand() {
	defer func() { companions.Refresh(".") }()
	run := func() { companions.Refresh(".") }
	run()
}

func pullCommand(items []int) {
	sort.Slice(items, func(i, j int) bool {
		companions.Refresh(".")
		return items[i] < items[j]
	})
}

var root = &Command{RunE: func([]string) error {
	companions.Refresh(".")
	return nil
}}

type logger struct{}

func (l *logger) logf(format string) {}

func newLogger() *logger { return &logger{} }

type sink struct{ logf func(string) }

func acpCommand() sink {
	l := newLogger()
	return sink{logf: l.logf}
}

func onDone() {}

func handlerTable() map[string]func() {
	return map[string]func(){"done": onDone}
}

func workerFor() *companions.Worker { return companions.Start(onDone) }

func unusedHelper() {}

// Exported is part of an internal-free package: public API, never reported.
func Exported() {}

type server struct{}

// ServeThing is an exported method nothing calls; it may satisfy an
// interface outside the module.
func (server) ServeThing() {}

func Main() {
	_ = companionsCommand()
	_ = connectCommand()
	daemonCommand()
	importCommand()
	pullCommand(nil)
	_ = root
	_ = acpCommand()
	_ = handlerTable()
	_ = workerFor()
	_ = server{}
}
