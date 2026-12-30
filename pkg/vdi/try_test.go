package vdi

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A try leaves no VM behind and changes no desktop, whether the template is good or not.
func TestTryTemplate(t *testing.T) {
	settles := trySettles
	trySettles = 5 * time.Millisecond
	t.Cleanup(func() { trySettles = settles })
	answers := func(string) string { return "True" }
	for name, c := range map[string]struct {
		agent func(string) string
		prep  func(*testing.T, *simKube)
		stays bool // a VM with the name
		says  string
		bad   bool
	}{
		"good":  {agent: answers},
		"mute":  {agent: func(string) string { return "" }, says: "qemu-guest-agent", bad: true},
		"again": {agent: answers, prep: func(t *testing.T, s *simKube) { s.addVM("golden-2-try", map[string]string{labelTry: "desk"}, nil) }},
		"stopped before the label": {agent: answers, prep: func(t *testing.T, s *simKube) {
			s.addVM("golden-2-try", nil, nil)
			s.done = append(s.done, &simClone{from: "golden-2", to: "golden-2-try"})
		}},
		"somebody's VM": {agent: answers, stays: true, says: "rename or delete", prep: func(t *testing.T, s *simKube) { s.addVM("golden-2-try", nil, nil) }},
		"no clone":      {agent: answers, says: "could not make the clone", prep: func(t *testing.T, s *simKube) { s.cloneFault = 1 }},
	} {
		t.Run(name, func(t *testing.T) {
			s := poolKind{ephemeral: true}.make(t, 1, 2)
			s.addVM("golden-2", nil, nil)
			s.agent = c.agent
			if c.prep != nil {
				c.prep(t, s)
			}
			before := []any{meta(s.objects["vm/desk-1"])["uid"], meta(s.objects["vm/desk-2"])["uid"]}
			err := TryTemplate(simNS, "desk", "golden-2", 60*time.Millisecond)
			if (err != nil) != (c.says != "") || err != nil && !strings.Contains(err.Error(), c.says) || errors.Is(err, ErrTemplateBad) != c.bad {
				t.Fatalf("%v\n%s", err, strings.Join(s.log, "\n"))
			}
			if (s.objects["vm/golden-2-try"] != nil) != c.stays {
				t.Error("the VM of the try")
			}
			if s.objects["vm/golden-2"] == nil || meta(s.objects["vm/desk-1"])["uid"] != before[0] || meta(s.objects["vm/desk-2"])["uid"] != before[1] {
				t.Error("something else changed")
			}
		})
	}
}

// A guest that restarts again and again answers now and then.
func TestTryTemplate_AgentThatComesAndGoes(t *testing.T) {
	settles := trySettles
	trySettles = 20 * time.Millisecond
	t.Cleanup(func() { trySettles = settles })
	s := poolKind{ephemeral: true}.make(t, 1, 1)
	begin := time.Now()
	s.agent = func(string) string {
		if time.Since(begin)/(5*time.Millisecond)%2 == 0 {
			return "True"
		}
		return "False"
	}
	s.addVM("golden-2", nil, nil)
	if err := TryTemplate(simNS, "desk", "golden-2", 200*time.Millisecond); !errors.Is(err, ErrTemplateBad) {
		t.Fatal(err)
	}
}
