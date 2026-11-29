package phones

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectingAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "phones.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const fingerprint = "f"
	pair := func(user string, claim Claim) (Phone, string) {
		t.Helper()
		code, _ := store.NewCode(user)
		p, token, _, err := store.Pair("client", claim, Proof(code, "phone", fingerprint), fingerprint)
		if err != nil {
			t.Fatal(err)
		}
		return p, token
	}
	mine, other := strings.Repeat("a", 64), strings.Repeat("b", 64)

	// An earlier app says nothing about itself.
	first, old := pair("ann", Claim{Name: "itel"})
	if first.Name != "itel" || first.Returning {
		t.Fatalf("%+v", first)
	}
	// Connecting again with the token it had: the same folder, a new token.
	second, token := pair("ann", Claim{Name: "typed anew", Previous: old, Device: mine})
	if second.ID != first.ID || second.Name != "itel" || !second.Returning || len(store.List("ann")) != 1 {
		t.Fatalf("%+v %+v", second, store.List("ann"))
	}
	if _, ok := store.Authenticate(old, ""); ok {
		t.Fatal("the old token still works")
	}
	// After disconnecting, the token is gone: the device's number finds it.
	third, token := pair("ann", Claim{Name: "itel", Device: mine})
	if third.ID != first.ID || len(store.List("ann")) != 1 {
		t.Fatalf("%+v", store.List("ann"))
	}

	// Another device of the same model gets its own folder, as does a computer
	// or another person with the same number.
	for _, c := range []struct {
		user  string
		claim Claim
		name  string
	}{
		{"ann", Claim{Name: "itel", Device: other}, "itel 2"},
		{"ann", Claim{Name: "itel", Device: mine, Kind: Computer, Previous: token}, "itel 3"},
		{"bob", Claim{Name: "itel", Device: mine, Previous: token}, "itel"},
		{"ann", Claim{Name: "itel"}, "itel 4"},
		{"ann", Claim{Name: "itel", Device: "not a number"}, "itel 5"},
	} {
		if p, _ := pair(c.user, c.claim); p.Returning || p.Name != c.name {
			t.Fatalf("%+v: got %+v", c.claim, p)
		}
	}

	// A pairing from before learns the number from the updated app's requests.
	learned, legacy := pair("cat", Claim{Name: "tablet"})
	if _, ok := store.Authenticate(legacy, strings.Repeat("c", 64)); !ok {
		t.Fatal("refused")
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	store = reopened
	if again, _ := pair("cat", Claim{Name: "tablet", Device: strings.Repeat("c", 64)}); again.ID != learned.ID {
		t.Fatalf("%+v", again)
	}
	for _, p := range store.List("ann") {
		if p.TokenHash != "" || p.Device != "" {
			t.Fatal("secrets listed")
		}
	}
}
