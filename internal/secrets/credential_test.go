package secrets

import (
	"testing"
	"time"

	"github.com/mondaycom/mcli/internal/config"
	"github.com/zalando/go-keyring"
)

func TestKeychainCredentialRecord(t *testing.T) {
	keyring.MockInit()
	st, err := Open(config.BackendKeychain, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = st.Available(); err != nil {
		t.Fatal(err)
	}
	want := Credential{Method: "oauth", ClientID: "app", ClientSecret: "secret", AccessToken: "access", RefreshToken: "refresh", ExpiresAt: time.Now().UTC().Truncate(time.Second), Scope: "me:read"}
	if err = WriteCredential(st, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCredential(st)
	want.Version = 1
	if err != nil || got != want {
		t.Fatal("keychain credential round trip failed")
	}
	if got.Header() != "Bearer access" {
		t.Fatal("incorrect OAuth header")
	}
	if err = st.Put("legacy-api-token"); err != nil {
		t.Fatal(err)
	}
	got, err = ReadCredential(st)
	if err != nil || got.Header() != "legacy-api-token" {
		t.Fatal("legacy keychain token not preserved")
	}
	if err = st.Put(`{"version":99,"method":"oauth","access_token":"test"}`); err != nil {
		t.Fatal(err)
	}
	if _, err = ReadCredential(st); err == nil {
		t.Fatal("accepted unknown credential version")
	}
	if err = st.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err = ReadCredential(st); err == nil {
		t.Fatal("deleted credential still exists")
	}
}
