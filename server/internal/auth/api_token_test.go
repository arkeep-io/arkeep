package auth

import (
	"bytes"
	"context"
	"testing"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/db/dbtest"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

func TestAPITokenScopeAllows(t *testing.T) {
	tests := []struct {
		scope, need string
		want        bool
	}{
		{APITokenScopeRead, APITokenScopeRead, true},
		{APITokenScopeRead, APITokenScopeOperate, false},
		{APITokenScopeRead, APITokenScopeWrite, false},
		{APITokenScopeOperate, APITokenScopeRead, true},
		{APITokenScopeOperate, APITokenScopeOperate, true},
		{APITokenScopeOperate, APITokenScopeWrite, false},
		{APITokenScopeWrite, APITokenScopeRead, true},
		{APITokenScopeWrite, APITokenScopeOperate, true},
		{APITokenScopeWrite, APITokenScopeWrite, true},
		{"admin", APITokenScopeRead, false},
		{"", APITokenScopeRead, false},
		{APITokenScopeWrite, "admin", false},
	}
	for _, tt := range tests {
		if got := APITokenScopeAllows(tt.scope, tt.need); got != tt.want {
			t.Errorf("APITokenScopeAllows(%q, %q) = %v, want %v", tt.scope, tt.need, got, tt.want)
		}
	}
}

func TestEffectiveAPITokenScope(t *testing.T) {
	tests := []struct {
		scope, role, want string
	}{
		{APITokenScopeRead, "admin", APITokenScopeRead},
		{APITokenScopeOperate, "admin", APITokenScopeOperate},
		{APITokenScopeWrite, "admin", APITokenScopeWrite},
		{APITokenScopeRead, "user", APITokenScopeRead},
		// An owner who lost the admin role keeps a read-only token.
		{APITokenScopeOperate, "user", APITokenScopeRead},
		{APITokenScopeWrite, "user", APITokenScopeRead},
		{APITokenScopeWrite, "", APITokenScopeRead},
		{"admin", "admin", ""},
	}
	for _, tt := range tests {
		if got := EffectiveAPITokenScope(tt.scope, tt.role); got != tt.want {
			t.Errorf("EffectiveAPITokenScope(%q, %q) = %q, want %q", tt.scope, tt.role, got, tt.want)
		}
	}
}

// TestValidateAPIToken_RoleFollowsScope: a read token carries the "user" role
// whatever its owner's role; an operate or write token carries its owner's
// role, which drops to "user" when the owner is no longer an admin; a token
// with an unknown scope is refused.
func TestValidateAPIToken_RoleFollowsScope(t *testing.T) {
	if err := db.InitEncryption(bytes.Repeat([]byte("k"), 32)); err != nil {
		t.Fatalf("db.InitEncryption: %v", err)
	}
	gdb := dbtest.New(t)
	users := repositories.NewUserRepository(gdb)
	tokens := repositories.NewAPITokenRepository(gdb)
	v := NewAPITokenValidator(tokens, users, zap.NewNop())
	ctx := context.Background()

	admin := &db.User{Email: "admin@example.com", DisplayName: "A", Role: "admin", IsActive: true}
	if err := users.Create(ctx, admin); err != nil {
		t.Fatalf("create user: %v", err)
	}
	newToken := func(scope string) string {
		t.Helper()
		raw, hash, hint, err := GenerateAPIToken()
		if err != nil {
			t.Fatal(err)
		}
		if err := tokens.Create(ctx, &db.APIToken{UserID: admin.ID, Name: scope, TokenHash: hash, Hint: hint, Scope: scope}); err != nil {
			t.Fatalf("create token: %v", err)
		}
		return raw
	}
	read, operate, write, unknown := newToken(APITokenScopeRead), newToken(APITokenScopeOperate), newToken(APITokenScopeWrite), newToken("admin")

	for _, tt := range []struct{ scope, raw, role string }{
		{APITokenScopeRead, read, "user"},
		{APITokenScopeOperate, operate, "admin"},
		{APITokenScopeWrite, write, "admin"},
	} {
		claims, _, err := v.ValidateAPIToken(ctx, tt.raw)
		if err != nil {
			t.Fatalf("ValidateAPIToken(%s token): %v", tt.scope, err)
		}
		if claims.Role != tt.role {
			t.Errorf("%s token: role = %q, want %q", tt.scope, claims.Role, tt.role)
		}
	}
	if _, _, err := v.ValidateAPIToken(ctx, unknown); err == nil {
		t.Error("a token with an unknown scope is accepted")
	}

	admin.Role = "user"
	if err := users.Update(ctx, admin); err != nil {
		t.Fatal(err)
	}
	claims, _, err := v.ValidateAPIToken(ctx, write)
	if err != nil {
		t.Fatal(err)
	}
	if claims.Role != "user" {
		t.Errorf("write token of a demoted owner: role = %q, want user", claims.Role)
	}
}
