package edit

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
)

// memberNames are the other names that the fields of a member have for a person.
var memberNames = map[string]string{"provider": "adapter", "partners": "alternates", "share": "adapter_strategy"}

// Member is everything about a member: its place in the team and its profile.
func Member(config Document, name string) (Document, error) {
	member, err := entry(config, "team", "member", name)
	if err != nil {
		return nil, err
	}
	out := Document{}
	if profile, err := entry(config, "profiles", "profile", text(member["profile"])); err == nil {
		maps.Copy(out, profile)
	}
	maps.Copy(out, member)
	return out, nil
}

// AddMember adds a member. Without a role to read from, it can only read files.
// like is the member that it copies, or "".
func AddMember(config Document, name, like string, changes []Change) error {
	if err := newEntry(config, "team", "member", name); err != nil {
		return err
	}
	profiles := section(config, "profiles")
	member, profile := Document{}, Document{"access": manifest.AccessReadOnly}
	if like != "" {
		source, err := Member(config, like)
		if err != nil {
			return err
		}
		member, profile = splitMember(source)
		// The copy is its own, down to the lists.
		if member, err = clone(member); err != nil {
			return err
		}
		if profile, err = clone(profile); err != nil {
			return err
		}
	}
	if !slices.ContainsFunc(changes, func(c Change) bool { return c.Path == "profile" }) {
		member["profile"] = freeName(name, profiles)
		profiles[text(member["profile"])] = profile
	}
	section(config, "team")[name] = member
	if err := changeMember(config, name, changes); err != nil {
		return err
	}
	if member["role"] == nil {
		return errors.New("a member needs its role=ROLE, and its provider=PROVIDER")
	}
	if text(member["description"]) == "" {
		member["description"] = member["role"]
	}
	// Antigravity cannot turn its web search off, so it refuses network false.
	if _, set := profile["network"]; !set && slices.Contains(providersOf(profile), "antigravity") {
		profile["network"] = true
	}
	return nil
}

// DefineMember adds a member from the definition that Member returns, with some changes.
func DefineMember(config Document, name string, definition Document, changes []Change) error {
	if err := newEntry(config, "team", "member", name); err != nil {
		return err
	}
	// The profile of the definition is the name that it had where it comes from.
	delete(definition, "profile")
	section(config, "team")[name] = Document{"profile": freeName(name, section(config, "profiles"))}
	if err := ReplaceMember(config, name, definition); err != nil {
		return err
	}
	return SetMember(config, name, changes)
}

// SetMember changes fields of a member.
func SetMember(config Document, name string, changes []Change) error {
	if _, err := entry(config, "team", "member", name); err != nil {
		return err
	}
	return changeMember(config, name, changes)
}

// ReplaceMember gives a member the definition that Member returns.
func ReplaceMember(config Document, name string, definition Document) error {
	member, err := entry(config, "team", "member", name)
	if err != nil {
		return err
	}
	place, profile := splitMember(definition)
	id := text(member["profile"])
	if given := text(place["profile"]); given != "" {
		id = given
	}
	place["profile"] = id
	section(config, "team")[name] = place
	section(config, "profiles")[id] = profile
	return nil
}

// splitMember parts what the team says of a member from what its profile says.
func splitMember(member Document) (place, profile Document) {
	place, profile = Document{}, Document{}
	own := fieldsOf(reflect.TypeFor[manifest.TeamMember]())
	for field, value := range member {
		if _, ok := own[field]; ok {
			place[field] = value
		} else {
			profile[field] = value
		}
	}
	return place, profile
}

func clone(d Document) (Document, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	return Read(raw)
}

// changeMember makes each change in the team or in the profile, where its field is.
func changeMember(config Document, name string, changes []Change) error {
	member, err := entry(config, "team", "member", name)
	if err != nil {
		return err
	}
	places := placesOf(config, member)
	inTeam, inProfile := fieldsOf(reflect.TypeFor[manifest.TeamMember]()), fieldsOf(reflect.TypeFor[manifest.Profile]())
	for _, c := range changes {
		if other, ok := memberNames[c.first()]; ok {
			c.Path = other + strings.TrimPrefix(c.Path, c.first())
		}
		_, own := inTeam[c.first()]
		_, known := inProfile[c.first()]
		switch {
		case own:
			err = setFields(member, reflect.TypeFor[manifest.TeamMember](), "a member", []Change{c})
		case !known:
			fields := slices.Sorted(maps.Keys(inProfile))
			return unknownField("a member", c.first(), append([]string{"role", "description", "max_parallel"}, fields...))
		default:
			profile, found := entry(config, "profiles", "profile", text(member["profile"]))
			if found != nil {
				return found
			}
			err = setFields(profile, reflect.TypeFor[manifest.Profile](), "a member", []Change{c})
		}
		if err != nil {
			return err
		}
	}
	makeRoom(config, member, places, slices.ContainsFunc(changes, func(c Change) bool { return c.Path == "max_parallel" }))
	return nil
}

func providersOf(profile Document) []string {
	out := []string{text(profile["adapter"])}
	others, _ := profile["alternates"].([]any)
	for _, other := range others {
		if o, ok := other.(Document); ok {
			out = append(out, text(o["adapter"]))
		}
	}
	return out
}

// placesOf is how many tasks the providers of a member take at once: providers
// that take turns work at the same time.
func placesOf(config, member Document) int {
	profile, err := entry(config, "profiles", "profile", text(member["profile"]))
	if err != nil || profile["adapter_strategy"] != any("rotate") {
		return 1
	}
	return len(providersOf(profile))
}

// makeRoom follows a change in how many providers take turns: the member gets a
// place for each one, and the team and its projects room for them.
func makeRoom(config, member Document, before int, chosen bool) {
	now := placesOf(config, member)
	if chosen || now == before || number(member["max_parallel"]) != before {
		return
	}
	member["max_parallel"] = count(now)
	if now < before {
		return
	}
	config["max_slots"] = count(number(config["max_slots"]) + now - before)
	eachOf(config, "projects", func(_ string, project Document) {
		project["max_parallel"] = count(number(project["max_parallel"]) + now - before)
	})
}

// number is a limit of the configuration, which is 1 when it is not there.
func number(value any) int {
	n, ok := value.(json.Number)
	if !ok {
		return 1
	}
	i, err := n.Int64()
	if err != nil {
		return 1
	}
	return int(i)
}

func count(n int) json.Number { return json.Number(strconv.Itoa(n)) }

// RemoveMember takes a member out, with its profile when nobody else has it. It
// refuses while a step names that profile, because the step would go on with it.
func RemoveMember(config Document, name string) error {
	member, err := entry(config, "team", "member", name)
	if err != nil {
		return err
	}
	id := text(member["profile"])
	shared := false
	eachOf(config, "team", func(other string, m Document) { shared = shared || other != name && text(m["profile"]) == id })
	if !shared {
		var steps []string
		eachOf(config, "workflows", func(workflow string, w Document) {
			eachStep(w["steps"], func(step Document) {
				if text(step["profile"]) == id {
					steps = append(steps, workflow+" steps."+text(step["id"])+".profile")
				}
			})
		})
		if len(steps) > 0 {
			return fmt.Errorf("the member %s does steps by name: give them to another profile first, with goworker workflows set %s=PROFILE", name, strings.Join(steps, "=PROFILE and "))
		}
		removeEntry(config, "profiles", id)
	}
	removeEntry(config, "team", name)
	return nil
}

// Grant gives a tool to members.
func Grant(config Document, tool string, members []string) error {
	for _, name := range members {
		if err := SetMember(config, name, []Change{{Path: "tools", Op: opAdd, Value: tool}}); err != nil {
			return err
		}
	}
	return nil
}
