package functions

import (
	"regexp"
	"slices"
	"strings"
)

var pythonTypes = map[string]string{"str": Text, "int": Integer, "float": Decimal, "bool": Boolean}

// pythonReaches are the modules with which a program leaves its process.
var pythonReaches = []string{"urllib", "http", "socket", "ssl", "smtplib", "ftplib", "imaplib", "poplib", "telnetlib", "xmlrpc", "subprocess", "asyncio", "ctypes", "multiprocessing", "webbrowser", "socketserver"}

var (
	pythonClass  = regexp.MustCompile(`^class\s+(Input|Output)\b.*:`)
	pythonField  = regexp.MustCompile(`^\s+(\w+)\s*:\s*([^=#]+?)\s*(=[^#]*)?(?:#\s*(.*))?$`)
	pythonRun    = regexp.MustCompile(`^def\s+run\s*\(\s*\w+\s*(?::\s*["']?Input["']?\s*)?\)\s*(?:->\s*["']?Output["']?\s*)?:`)
	pythonImport = regexp.MustCompile(`^\s*(?:from\s+([\w.]+)\s+import\b|import\s+(.+))`)
	pythonKey    = regexp.MustCompile(`\b(?:getenv|environ\.get)\(\s*["'](\w+)["']|\benviron\[\s*["'](\w+)["']\s*\]`)
	// pythonOwnWay is how code reaches the network or a program without urllib.request.
	pythonOwnWay = regexp.MustCompile(`\b(?:build_opener|install_opener|OpenerDirector|HTTPHandler|HTTPSHandler|os\.system|os\.popen|os\.exec\w+|os\.spawn\w+|__import__|importlib)\b`)
	pythonShell  = regexp.MustCompile(`\bos\.(?:system|popen|exec\w+|spawn\w+)\b`)
)

// describePython reads the lines of the code. It understands the shape that the
// starting points have; whether the rest is right, Python says when it checks it.
func describePython(source string) (Description, []Problem) {
	var d Description
	var problems []Problem
	classes := map[string]int{}
	run, ownWay := false, false
	inside := ""
	for i, line := range strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n") {
		if line != "" && !strings.ContainsAny(line[:1], " \t#)") {
			inside = ""
		}
		if m := pythonClass.FindStringSubmatch(line); m != nil {
			inside = m[1]
			classes[inside] = i + 1
			continue
		}
		run = run || pythonRun.MatchString(line)
		code, _, _ := strings.Cut(line, "#")
		for _, m := range pythonKey.FindAllStringSubmatch(code, -1) {
			d.Keys = addKey(d.Keys, m[1]+m[2])
		}
		ownWay = ownWay || pythonOwnWay.MatchString(code)
		d.Network = d.Network || pythonShell.MatchString(code)
		for _, module := range pythonModules(code) {
			top, _, _ := strings.Cut(module, ".")
			if module == "urllib.parse" || !slices.Contains(pythonReaches, top) {
				continue
			}
			d.Network = true
			ownWay = ownWay || top != "urllib"
		}
		if inside == "" {
			continue
		}
		field, problem := pythonFieldOf(line)
		switch {
		case problem != nil:
			problem.Line = i + 1
			problems = append(problems, *problem)
		case field == nil:
		case inside == "Input":
			d.Inputs = append(d.Inputs, *field)
		default:
			d.Outputs = append(d.Outputs, *field)
		}
	}
	for _, need := range []struct {
		found         bool
		code, message string
	}{
		{classes["Input"] > 0, NoInput, "the code needs a dataclass Input with what goes in"},
		{classes["Output"] > 0, NoOutput, "the code needs a dataclass Output with what comes out"},
		{run, NoRun, "the code needs: def run(data: Input) -> Output:"},
	} {
		if !need.found {
			problems = append(problems, Problem{Code: need.code, Message: need.message})
		}
	}
	d.Rehearsable = d.Network && !ownWay
	return d, problems
}

func pythonFieldOf(line string) (*Field, *Problem) {
	m := pythonField.FindStringSubmatch(line)
	if m == nil || strings.HasPrefix(strings.TrimSpace(line), "def ") {
		return nil, nil
	}
	kind := pythonTypes[m[2]]
	switch {
	case kind == "":
		return nil, &Problem{Code: FieldType, Message: "a field must be str, int, float or bool"}
	case !fieldName(m[1]):
		return nil, &Problem{Code: FieldName, Message: "the name of a field has only letters, digits and _"}
	}
	return &Field{Name: m[1], Type: kind, Description: strings.TrimSpace(m[4]), Optional: m[3] != ""}, nil
}

// pythonModules returns the modules that a line imports.
func pythonModules(line string) []string {
	m := pythonImport.FindStringSubmatch(line)
	if m == nil {
		return nil
	}
	if m[1] != "" {
		// from urllib import request
		if _, names, _ := strings.Cut(line, "import"); m[1] == "urllib" {
			return []string{"urllib." + strings.TrimSpace(names)}
		}
		return []string{m[1]}
	}
	var modules []string
	for name := range strings.SplitSeq(m[2], ",") {
		name, _, _ = strings.Cut(strings.TrimSpace(name), " ")
		modules = append(modules, name)
	}
	return modules
}
