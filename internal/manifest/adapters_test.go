package manifest

// Test adapter names. The package itself knows none.
const (
	adapterFake  = "fake"
	adapterCodex = "codex"
)

var testAdapters = Adapters{
	{Name: adapterFake, DefaultShell: ShellNone},
	{Name: "command", DefaultShell: ShellNone, Shells: []string{ShellNone}},
	{Name: adapterCodex, DefaultShell: ShellReadOnly, Shells: []string{ShellReadOnly, ShellWorkspace}, AcceptsExecutable: true},
}
