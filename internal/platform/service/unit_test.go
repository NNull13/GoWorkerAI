package service

import (
	"bytes"
	"embed"
	"encoding/xml"
	"flag"
	"os"
	"reflect"
	"strings"
	"testing"
)

//go:embed testdata
var testdata embed.FS

var update = flag.Bool("update", false, "regenerate service golden files")

func exampleUnit() Unit {
	return Unit{Label, "/opt/goworker/bin/goworker", "/var/goworker/state", "/var/goworker/state/logs/daemon.log", "/home/user/.local/bin:/usr/bin:/bin"}
}

func TestUnitGoldens(t *testing.T) {
	for _, tt := range []struct {
		name   string
		render func(Unit) ([]byte, error)
	}{
		{"goworker.plist", Launchd},
		{"goworker.service", Systemd},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.render(exampleUnit())
			if err != nil {
				t.Fatal(err)
			}
			path := "testdata/" + tt.name
			if *update {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := testdata.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("definition differs from %s:\n%s", path, got)
			}
		})
	}
}

func TestUnitEscaping(t *testing.T) {
	u := exampleUnit()
	u.Label = `example.&<"label`
	u.Executable = `/opt/my programs/go"worker\bin`
	u.StateDir = `/var/space & <"${HOME}">\state`
	u.LogPath = u.StateDir + "/logs/daemon.log"
	u.Path = `/my "tools"\bin:bin::/100%/$HOME/<bin>:/usr/bin:/usr/bin`
	plist, err := Launchd(u)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		XMLName xml.Name `xml:"plist"`
		Strings []string `xml:"dict>string"`
		Args    []string `xml:"dict>array>string"`
		Path    []string `xml:"dict>dict>string"`
	}
	if err := xml.Unmarshal(plist, &decoded); err != nil {
		t.Fatal(err)
	}
	if want := []string{u.Label, u.LogPath, u.LogPath, "Background"}; !reflect.DeepEqual(decoded.Strings, want) {
		t.Errorf("plist strings = %q, want %q", decoded.Strings, want)
	}
	if want := []string{u.Executable, "--state-dir", u.StateDir, "serve"}; !reflect.DeepEqual(decoded.Args, want) {
		t.Errorf("plist arguments = %q, want %q", decoded.Args, want)
	}
	if want := []string{`/my "tools"\bin:/100%/$HOME/<bin>:/usr/bin`}; !reflect.DeepEqual(decoded.Path, want) {
		t.Errorf("plist PATH = %q, want %q", decoded.Path, want)
	}

	unit, err := Systemd(u)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`ExecStart=:"/opt/my programs/go\"worker\\bin" --state-dir "/var/space & <\"${HOME}\">\\state" serve`,
		`Environment="PATH=/my \"tools\"\\bin:/100%%/$HOME/<bin>:/usr/bin"`,
	} {
		if !strings.Contains(string(unit), want+"\n") {
			t.Errorf("expected %s in definition:\n%s", want, unit)
		}
	}
	for _, stream := range []string{"StandardOutput", "StandardError"} {
		if !strings.Contains(string(unit), stream+"=append:"+u.LogPath+"\n") {
			t.Errorf("log path changed in definition:\n%s", unit)
		}
	}
}

func TestUnitValidation(t *testing.T) {
	for name, change := range map[string]func(*Unit){
		"empty label":     func(u *Unit) { u.Label = "" },
		"control label":   func(u *Unit) { u.Label = "test\tlabel" },
		"relative binary": func(u *Unit) { u.Executable = "goworker" },
		"empty state":     func(u *Unit) { u.StateDir = "" },
		"relative log":    func(u *Unit) { u.LogPath = "logs/daemon.log" },
		"control log":     func(u *Unit) { u.LogPath = "/var/log\x00file" },
		"newline path":    func(u *Unit) { u.StateDir = "/var/state\nextra" },
		"invalid text":    func(u *Unit) { u.Executable = "/opt/bin/\xff" },
	} {
		t.Run(name, func(t *testing.T) {
			u := exampleUnit()
			change(&u)
			if _, err := Launchd(u); err == nil {
				t.Error("Launchd accepted invalid unit")
			}
			if _, err := Systemd(u); err == nil {
				t.Error("Systemd accepted invalid unit")
			}
		})
	}
	u := exampleUnit()
	u.StateDir += "%n"
	if _, err := Systemd(u); err == nil {
		t.Error("Systemd accepted a specifier in a path")
	}
	if _, err := Launchd(u); err != nil {
		t.Errorf("Launchd rejected a percent sign: %v", err)
	}
}
