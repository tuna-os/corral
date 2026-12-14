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
	if f.count["fresh-key"] == 0 {
		t.Fatal("fresh key not counted")
	}
}

// A key with one failure is the only kind a full table drops, so the keys
// around it decide whether it is dropped. Whatever they are, one key gets no
// more than failureLimit guesses in a window.
func TestFailures_FullTableDoesNotResetAKeyWithOneFailure(t *testing.T) {
	for name, perKey := range map[string]int{"others failed once": 1, "others failed twice": 2} {
		f := &failures{}
		for i := 0; i < failureKeys-1; i++ {
			for range perKey {
				f.fail("fill" + strconv.Itoa(i))
			}
		}
		guesses := 0
		for i := 0; i < 5*failureLimit && !f.blocked("basic|alice"); i++ {
			f.fail("basic|alice")
			guesses++
			f.fail("spare" + strconv.Itoa(i)) // a key not seen before, after each guess
		}
		if guesses > failureLimit {
			t.Errorf("%s: %d guesses went through for one key, want at most %d", name, guesses, failureLimit)
		}
		if !f.blocked("basic|alice") {
			t.Errorf("%s: key not blocked after %d guesses", name, guesses)
		}
		if len(f.count) > failureKeys {
			t.Errorf("%s: table grew past its bound: %d", name, len(f.count))
		}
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
