package archtest

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The operator API, the CLI, the operator MCP server and the desktop app must
// reach the same actions. Each route of internal/api/handler.go names the
// client methods that call it; a surface reaches the route when its code calls
// one of them. A surface that does not must say why here, so a missing action
// is a decision and not an accident.
var parityRoutes = map[string][]string{
	"GET /config":                        {"GetConfig"},
	"GET /config/doctor":                 {"DoctorConfig"},
	"POST /config":                       {"PublishConfig"},
	"POST /config/preview":               {"PreviewConfig"},
	"POST /decisions/try":                {"TryDecision"},
	"GET /events":                        {"Events"},
	"GET /hub":                           {"Hub"},
	"GET /inbox":                         {"Inbox"},
	"GET /providers":                     {"Providers"},
	"GET /limits":                        {"Limits"},
	"GET /tasks":                         {"ListTasks"},
	"POST /tasks":                        {"SubmitTask"},
	"GET /tasks/{id}":                    {"GetTask"},
	"GET /tasks/{id}/events":             {"TaskEvents"},
	"GET /tasks/{id}/diff":               {"TaskDiff"},
	"GET /tasks/{id}/logs":               {"TaskLogs", "TaskLog"},
	"GET /tasks/{id}/report":             {"TaskReport"},
	"POST /tasks/{id}/cancel":            {"CancelTask", "CancelTaskTree"},
	"POST /tasks/{id}/handle":            {"HandleTask"},
	"POST /tasks/{id}/deliver":           {"DeliverTask"},
	"POST /tasks/{id}/resolve":           {"ResolveConflict"},
	"POST /tasks/{id}/repin":             {"RepinTask"},
	"POST /tasks/{id}/path":              {"ChoosePath"},
	"POST /tasks/{id}/answer":            {"AnswerTask"},
	"GET /tasks/{id}/result":             {"TaskResult"},
	"GET /workflows":                     {"Workflows"},
	"GET /tasks/{id}/recovery":           {"Recovery"},
	"POST /tasks/{id}/recovery/{action}": {"Recover"},
	"GET /approvals":                     {"ListApprovals"},
	"GET /approvals/{id}":                {"GetApproval"},
	"POST /approvals/{id}":               {"Decide"},
	"GET /usage":                         {"Usage"},
	"GET /team":                          {"Team"},
	"GET /team/work":                     {"TeamWork"},
	"GET /storage":                       {"StorageStats"},
	"POST /storage/prune":                {"PruneStorage"},
	"POST /shutdown":                     {"Shutdown"},
	"POST /pause":                        {"Pause"},
	"POST /resume":                       {"Resume", "ResumeForce"},
	"POST /autonomy/pause":               {"PauseAutonomy"},
	"POST /autonomy/resume":              {"ResumeAutonomy"},
	"POST /start-approval":               {"SetStartApproval"},
	"POST /tasks/{id}/start":             {"DecideStart"},
	"GET /triggers":                      {"ListTriggers"},
	"POST /triggers/try":                 {"TryTrigger"},
	"POST /triggers/{id}/fire":           {"FireTrigger"},
	"POST /triggers/{id}/start":          {"StartTrigger"},
	"POST /triggers/{id}/password":       {"SetTriggerPassword"},
	"POST /triggers/{id}/key":            {"CreateWebhookKey"},
	"GET /webhooks":                      {"Webhooks"},
	"POST /triggers/{id}/pause":          {"PauseTrigger"},
	"POST /triggers/{id}/resume":         {"ResumeTrigger"},
	"GET /whoami":                        {"WhoAmI"},
	"POST /tools/try":                    {"TryTool"},
	"GET /functions":                     {"Functions"},
	"POST /functions/{name}":             {"SaveFunction"},
	"POST /functions/{name}/discard":     {"DiscardFunction"},
	"POST /functions/{name}/check":       {"CheckFunction"},
	"POST /functions/{name}/try":         {"TryFunction"},
	"POST /functions/{name}/publish":     {"PublishFunction"},
	"POST /languages/{name}/install":     {"InstallLanguage"},
	"GET /secrets":                       {"Secrets"},
	"POST /secrets/{name}":               {"SetSecret"},
	"GET /tokens":                        {"ListTokens"},
	"POST /tokens":                       {"CreateToken"},
	"POST /tokens/{name}/revoke":         {"RevokeToken"},
}

// paritySurfaces are the directories whose code makes up each surface.
var paritySurfaces = map[string]string{
	"cli":     "../cli",
	"mcp":     "../agentmcp",
	"desktop": "../../desktop/internal/app",
}

// parityGaps says, per surface and route, why the surface does not reach it.
// A reason that starts with "Not offered yet" is a gap to decide on before the
// contract freezes.
var parityGaps = map[string]map[string]string{
	"cli": {
		"GET /providers":      "goworker doctor probes the provider CLIs itself, without a daemon.",
		"GET /team/work":      "The window compares members and models with it; goworker usage shows what they consumed.",
		"POST /tools/try":     "Not offered yet: goworker config validate checks a definition, and the window connects it.",
		"POST /decisions/try": "goworker config try reads a decision from a file, without a daemon.",
	},
	"mcp": {
		"GET /config/doctor":                 "Project diagnostics are for the operator.",
		"GET /limits":                        "Subscription usage is shown to the operator in the window and CLI.",
		"GET /config":                        "Not offered yet: an external coordinator cannot read the active configuration.",
		"POST /config":                       humanOnly,
		"POST /config/preview":               "An external coordinator cannot publish a configuration, so it has none to compare.",
		"POST /decisions/try":                "An external coordinator cannot edit a workflow, so it has no decision to try.",
		"GET /events":                        "task_wait and task_status return what a coordinator follows; the raw feed is for the CLI and the window.",
		"GET /tasks/{id}/diff":               "Not offered yet: a coordinator reviews the delivered branch, and a diff of up to 4 MiB does not fit its context.",
		"POST /tasks/{id}/cancel":            "Not offered yet: operatorHumanOnly keeps cancel from external coordinators, but the API lets a scoped token cancel what it submitted.",
		"POST /tasks/{id}/handle":            "Not offered yet: the API lets a scoped token mark a task handled.",
		"POST /tasks/{id}/deliver":           humanOnly,
		"POST /tasks/{id}/resolve":           humanOnly,
		"POST /tasks/{id}/path":              humanOnly,
		"GET /tasks/{id}/recovery":           "Not offered yet: recovering is for a person, but reading what recovery offers is not.",
		"POST /tasks/{id}/recovery/{action}": humanOnly,
		"GET /team/work":                     "Not offered yet: how well each member did is for the person who sets up the team.",
		"GET /storage":                       "Storage is daemon housekeeping for a person.",
		"POST /storage/prune":                humanOnly,
		"POST /shutdown":                     humanOnly,
		"POST /pause":                        humanOnly,
		"POST /resume":                       humanOnly,
		"POST /autonomy/pause":               humanOnly,
		"POST /autonomy/resume":              humanOnly,
		"POST /start-approval":               humanOnly,
		"POST /tasks/{id}/start":             humanOnly,
		"POST /triggers/try":                 "The API requires a person.",
		"POST /triggers/{id}/start":          "The API requires a person.",
		"POST /triggers/{id}/password":       humanOnly,
		"POST /triggers/{id}/key":            humanOnly,
		"GET /webhooks":                      "A person sets up what other programs can reach.",
		"POST /triggers/{id}/pause":          "The API requires a person.",
		"POST /triggers/{id}/resume":         "The API requires a person.",
		"GET /whoami":                        "Not offered yet: a coordinator cannot see its own scope.",
		"POST /tools/try":                    humanOnly,
		"GET /functions":                     "An agent sees the tools that it was given; a person writes them.",
		"POST /functions/{name}":             humanOnly,
		"POST /functions/{name}/discard":     humanOnly,
		"POST /functions/{name}/check":       humanOnly,
		"POST /functions/{name}/try":         humanOnly,
		"POST /functions/{name}/publish":     humanOnly,
		"POST /languages/{name}/install":     humanOnly,
		"GET /secrets":                       "Secrets are managed by a person.",
		"POST /secrets/{name}":               humanOnly,
		"GET /tokens":                        "Tokens are managed by a person.",
		"POST /tokens":                       humanOnly,
		"POST /tokens/{name}/revoke":         humanOnly,
	},
	"desktop": {
		"GET /workflows":             "The window reads the workflows from the configuration, which it edits.",
		"GET /tasks/{id}/result":     "The window shows the output, the changes and the links of a task on their own.",
		"GET /config/doctor":         "Project diagnostics are available through doctor.",
		"POST /config/preview":       "Not offered yet: the window asks to confirm the changed authority, without the old and new values.",
		"POST /shutdown":             "The window leaves the daemon running when it closes; goworker stop ends it.",
		"GET /storage":               "Storage housekeeping is in the CLI only.",
		"POST /storage/prune":        "Storage housekeeping is in the CLI only.",
		"GET /whoami":                "The window always acts as the person who owns the state directory.",
		"GET /tokens":                "Scoped tokens are managed in the CLI only.",
		"POST /tokens":               "Scoped tokens are managed in the CLI only.",
		"POST /tokens/{name}/revoke": "Scoped tokens are managed in the CLI only.",
	},
}

// humanOnly is the reason of a gap that operatorHumanOnly decides.
const humanOnly = "For a person only: operatorHumanOnly in internal/agentmcp keeps it from external coordinators."

func TestEveryActionIsReachableFromEverySurface(t *testing.T) {
	handler, err := os.ReadFile("../api/handler.go")
	if err != nil {
		t.Fatal(err)
	}
	var routes []string
	for _, m := range regexp.MustCompile(`\{"((?:GET|POST) /[^"]*)", (?:operate|person),`).FindAllSubmatch(handler, -1) {
		routes = append(routes, string(m[1]))
	}
	if len(routes) == 0 {
		t.Fatal("found no operator routes in internal/api/handler.go")
	}
	for _, route := range routes {
		if _, ok := parityRoutes[route]; !ok {
			t.Errorf("route %s is not in parityRoutes: name the client methods that call it", route)
		}
	}
	for route := range parityRoutes {
		if !slices.Contains(routes, route) {
			t.Errorf("parityRoutes lists %s, which internal/api/handler.go does not serve", route)
		}
	}
	for surface, gaps := range parityGaps {
		for route := range gaps {
			if !slices.Contains(routes, route) {
				t.Errorf("parityGaps[%s] lists %s, which internal/api/handler.go does not serve", surface, route)
			}
		}
	}
	for surface, dir := range paritySurfaces {
		code := surfaceCode(t, dir)
		for _, route := range routes {
			reaches := slices.ContainsFunc(parityRoutes[route], func(method string) bool {
				return regexp.MustCompile(`\.` + method + `\(`).MatchString(code)
			})
			reason, gap := parityGaps[surface][route]
			switch {
			case !reaches && !gap:
				t.Errorf("%s does not reach %s: offer it, or say why in parityGaps", surface, route)
			case reaches && gap:
				t.Errorf("%s reaches %s, so drop its parityGaps entry (%q)", surface, route, reason)
			}
		}
	}
}

// surfaceCode returns the non-test Go source of dir.
func surfaceCode(t *testing.T, dir string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no Go files in %s: %v", dir, err)
	}
	var b strings.Builder
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}
