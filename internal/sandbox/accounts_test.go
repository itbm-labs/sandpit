package sandbox

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// TestAccounts checks the accounts of a sandbox: the checks at create, the
// find of an existing sandbox, the registry for the readers of the secret
// store, the load after a restart and the removal.
func TestAccounts(t *testing.T) {
	accounts := secrets.NewAccounts()
	te := newTestEnv(t, func(_ *testEnv, o *Options) { o.Accounts = accounts })
	ctx := context.Background()
	if err := te.sec.Set(secrets.AccountScope("work"), "github", []byte("ghp_work")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		accounts map[string]string
		want     string
	}{
		{map[string]string{"github": "home"}, "the account home has no secret github"},
		{map[string]string{"openai": "work"}, "the account work has no secret openai"},
		{map[string]string{"nosuch": "work"}, "is not a credential service"},
		{map[string]string{"github": "Work"}, "the account name"},
		{map[string]string{"github": ""}, "the account name"},
	} {
		_, err := te.m.Create(ctx, CreateRequest{Agent: "shell", Name: "box", Accounts: tc.accounts})
		if xerr := wantCode(t, err, CodeInvalid); !strings.Contains(xerr.Message, tc.want) {
			t.Errorf("%v: %q", tc.accounts, xerr.Message)
		}
	}
	if accounts.Get("box", "github") != "" {
		t.Error("a refused create set an account")
	}

	want := map[string]string{"github": "work"}
	sb := te.create(CreateRequest{Agent: "shell", Name: "box", Accounts: want})
	if !maps.Equal(sb.Accounts, want) || accounts.Get("box", "github") != "work" || accounts.Get("box", "openai") != "" {
		t.Errorf("accounts %v, registry %q", sb.Accounts, accounts.Get("box", "github"))
	}
	// The same request, and a request with no account, find the sandbox.
	te.create(CreateRequest{Agent: "shell", Name: "box", Accounts: want})
	te.create(CreateRequest{Agent: "shell", Name: "box"})
	if err := te.sec.Set(secrets.AccountScope("home"), "github", []byte("ghp_home")); err != nil {
		t.Fatal(err)
	}
	_, err := te.m.Create(ctx, CreateRequest{Agent: "shell", Name: "box", Accounts: map[string]string{"github": "home"}})
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Message, "github=work") {
		t.Errorf("another account: %q", xerr.Message)
	}

	// After a restart of the daemon, the accounts are there again.
	accounts.Set("box", nil)
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	o := te.options()
	o.Accounts = accounts
	te.open(o)
	if got := te.get("box"); !maps.Equal(got.Accounts, want) || accounts.Get("box", "github") != "work" {
		t.Errorf("after a restart: %v, registry %q", got.Accounts, accounts.Get("box", "github"))
	}
	te.mustOp(te.m.Remove(ctx, "box", true))
	if accounts.Get("box", "github") != "" {
		t.Error("the registry keeps the account of a removed sandbox")
	}
}

// TestCreateRepairAccounts checks that a create that completes a sandbox
// changes its accounts to the accounts of the new request.
func TestCreateRepairAccounts(t *testing.T) {
	te := newTestEnv(t)
	for _, a := range []string{"work", "home"} {
		if err := te.sec.Set(secrets.AccountScope(a), "github", []byte("ghp_"+a)); err != nil {
			t.Fatal(err)
		}
	}
	accounts := secrets.NewAccounts()
	half := func(now map[string]string) {
		t.Helper()
		if err := te.m.Close(); err != nil {
			t.Fatal(err)
		}
		te.editState(te.get("box").ID, func(sb *Sandbox, ag *agentState) {
			sb.State, sb.Repair, sb.Template.Digest, *ag = StateCreating, RepairCreate, "", agentState{}
		})
		o := te.options()
		o.Accounts = accounts
		te.open(o)
		if got := te.create(CreateRequest{Agent: "shell", Name: "box", Accounts: now}); !maps.Equal(got.Accounts, now) || got.Repair != "" {
			t.Errorf("accounts %v, repair %q", got.Accounts, got.Repair)
		}
		if got := accounts.Get("box", "github"); got != now["github"] {
			t.Errorf("the registry has the account %q, want %q", got, now["github"])
		}
	}
	te.create(CreateRequest{Agent: "shell", Name: "box", Accounts: map[string]string{"github": "work"}})
	half(map[string]string{"github": "home"})
	half(nil)
}

// TestMoveAccounts checks that a moved sandbox keeps its accounts, and that
// the plan warns when the target host has no secret for one.
func TestMoveAccounts(t *testing.T) {
	src, _ := newMoveSource(t)
	if err := src.sec.Set(secrets.AccountScope("work"), "github", []byte("ghp_work")); err != nil {
		t.Fatal(err)
	}
	src.create(CreateRequest{Agent: "claude", Name: "app", Accounts: map[string]string{"github": "work"}})
	accounts := secrets.NewAccounts()
	dst := newMoveTarget(t, func(_ *testEnv, o *Options) { o.Accounts = accounts })
	plan, _, _ := moveSandbox(t, src, dst, "app", ImportOptions{})
	if !hasWarning(plan, "sandpit secret set github --account work") {
		t.Errorf("warnings %q", plan.Warnings)
	}
	if got := dst.get("app"); !maps.Equal(got.Accounts, map[string]string{"github": "work"}) || accounts.Get("app", "github") != "work" {
		t.Errorf("accounts %v", got.Accounts)
	}
}
