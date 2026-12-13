package main

import (
	"strconv"
	"testing"

	wa "github.com/go-webauthn/webauthn/webauthn"
)

func TestFailures_FullTableDoesNotLockOutNewKeys(t *testing.T) {
	f := &failures{}
	for i := 0; i < failureKeys+5; i++ {
		f.fail("k" + strconv.Itoa(i))
	}
	if f.blocked("fresh-key") {
		t.Fatal("a new key is refused because the table is full")
	}
	f.fail("fresh-key")
	if len(f.count) > failureKeys {
		t.Fatalf("table grew past its bound: %d", len(f.count))
	}
	if f.count["fresh-key"] != 1 {
		t.Fatalf("fresh key not counted: %d", f.count["fresh-key"])
	}
}

func TestFailures_FloodDoesNotResetAGuessedCounter(t *testing.T) {
	f := &failures{}
	for i := 0; i < failureLimit-1; i++ {
		f.fail("basic|alice")
	}
	for i := 0; i < 3*failureKeys; i++ {
		f.fail("flood" + strconv.Itoa(i))
	}
	if got := f.count["basic|alice"]; got != failureLimit-1 {
		t.Fatalf("guessed counter = %d after a flood, want %d", got, failureLimit-1)
	}
	f.fail("basic|alice")
	if !f.blocked("basic|alice") {
		t.Fatal("key not blocked at the limit after a flood")
	}
}

func TestFailures_NothingDroppableRefusesNewKeys(t *testing.T) {
	f := &failures{}
	for i := 0; i < failureKeys; i++ {
		k := "k" + strconv.Itoa(i)
		f.fail(k)
		f.fail(k)
	}
	if !f.blocked("fresh-key") {
		t.Fatal("a new key is let through uncounted when nothing can be dropped")
	}
	f.fail("fresh-key")
	if len(f.count) > failureKeys {
		t.Fatalf("table grew past its bound: %d", len(f.count))
	}
}

func TestCeremonies_FullTableKeepsEnrolments(t *testing.T) {
	pm := &passkeyManager{ceremonies: map[string]passkeyCeremony{}}
	enroll := pm.ceremony("enroll", "alice", &wa.SessionData{})
	for i := 0; i < maxCeremonies+5; i++ {
		if pm.ceremony("login", "", &wa.SessionData{}) == "" {
			t.Fatal("anonymous login refused while older logins could be dropped")
		}
	}
	if _, ok := pm.ceremonies[enroll]; !ok {
		t.Fatal("an anonymous flood dropped a pending enrolment")
	}
	if len(pm.ceremonies) > maxCeremonies {
		t.Fatalf("ceremonies grew past the cap: %d", len(pm.ceremonies))
	}
}
