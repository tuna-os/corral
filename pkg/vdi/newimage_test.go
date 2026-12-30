package vdi

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestGiveImage(t *testing.T) {
	root := Actor{Identity: "root", Admin: true}
	settles := trySettles
	trySettles = 5 * time.Millisecond
	t.Cleanup(func() { trySettles = settles })

	s := settingsPool(t, CreateOpts{Size: 2, Ephemeral: true, Home: &HomeSettings{Size: "20Gi"}})
	s.agent = func(string) string { return "True" }
	s.put("pvc", simObject{"metadata": simObject{"name": "golden-disk"}, "spec": simObject{
		"storageClassName": "fast", "resources": simObject{"requests": simObject{"storage": "60Gi"}},
	}})
	mustClaim(t, s, "alice")
	uid := func(name string) any { return meta(s.objects["vm/"+name])["uid"] }
	first, second := uid("desk-1"), uid("desk-2")
	b := simBroker(0)

	give := func(f ImageForm, build func(TemplateBuild) error) error {
		t.Helper()
		run, err := b.BeginImage(root, editPool, f, build)
		if err != nil {
			t.Fatal(err)
		}
		return run(io.Discard)
	}
	golden := func() string {
		now, err := b.ImageNow(root, editPool)
		if err != nil {
			t.Fatal(err)
		}
		return now.Template
	}

	// A build that fails changes nothing.
	fault := errors.New("no such image")
	if err := give(ImageForm{Image: "bluefin"}, func(TemplateBuild) error { return fault }); !errors.Is(err, fault) || golden() != "golden" || uid("desk-2") != second {
		t.Fatalf("%v, and the pool has %s", err, golden())
	}
	// A desktop of a pool has the files of its person.
	if err := give(ImageForm{From: "desk-1"}, nil); !errors.Is(err, ErrTemplateUsed) || golden() != "golden" {
		t.Fatalf("a desktop as the template: %v", err)
	}
	if err := give(ImageForm{From: "nope"}, nil); err == nil || golden() != "golden" {
		t.Fatalf("a template that is not there: %v", err)
	}

	var asked TemplateBuild
	err := give(ImageForm{Image: " bluefin ", Try: true}, func(t TemplateBuild) error {
		asked = t
		s.addVM(t.Name, nil, nil)
		return nil
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.log, "\n"))
	}
	if asked.Name != "desk-golden" || asked.Image != "bluefin" || !asked.Home || asked.Accounts || asked.Size.Disk != "60Gi" || asked.Size.StorageClass != "fast" || asked.Size.CPU == 0 {
		t.Errorf("asked to build %+v", asked)
	}
	if golden() != "desk-golden" || uid("desk-1") != first || uid("desk-2") == second || s.objects["vm/desk-golden-try"] != nil {
		t.Errorf("template %s; the used desktop stayed: %v; the free one is new: %v", golden(), uid("desk-1") == first, uid("desk-2") != second)
	}
	if len(b.images.all()) != 0 {
		t.Errorf("still %v", b.images.all())
	}
}

func TestVMSizeOr(t *testing.T) {
	old := VMSize{CPU: 4, Mem: "8Gi", Disk: "100Gi", StorageClass: "fast", SSHKey: "key"}
	if got := (VMSize{}).or(old); got != old {
		t.Errorf("%+v", got)
	}
	if got := (VMSize{CPU: 6, Disk: "120Gi"}).or(old); got.CPU != 6 || got.Disk != "120Gi" || got.Mem != "8Gi" {
		t.Errorf("%+v", got)
	}
	if got := (VMSize{}).or(VMSize{}); got.CPU != 2 || got.Mem != "4G" || got.Disk != "80Gi" {
		t.Errorf("%+v", got)
	}
}
