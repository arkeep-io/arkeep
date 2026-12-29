package auth

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/db/dbtest"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

// TestRefreshToken_RejectsExpired guards against a refresh path that skips the
// expiry check: the OIDC provider used to carry its own copy of the refresh
// logic without it, so a stored token past ExpiresAt would have been rotated.
func TestRefreshToken_RejectsExpired(t *testing.T) {
	if err := db.InitEncryption(bytes.Repeat([]byte("k"), 32)); err != nil {
		t.Fatalf("db.InitEncryption: %v", err)
	}
	gdb := dbtest.New(t)
	users := repositories.NewUserRepository(gdb)
	tokens := repositories.NewRefreshTokenRepository(gdb)
	jwtMgr, err := NewJWTManagerGenerated("arkeep-test")
	if err != nil {
		t.Fatalf("jwt: %v", err)
	}
	ctx := context.Background()

	user := &db.User{Email: "u@example.com", DisplayName: "U", Role: "user", IsActive: true}
	if err := users.Create(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}

	providers := map[string]interface {
		RefreshToken(context.Context, string) (*TokenPair, error)
	}{
		"local": NewLocalAuthProvider(users, tokens, jwtMgr, zap.NewNop()),
		"oidc":  NewOIDCAuthProvider(repositories.NewOIDCProviderRepository(gdb), users, tokens, repositories.NewAPITokenRepository(gdb), jwtMgr, zap.NewNop()),
	}
	for name, p := range providers {
		t.Run(name, func(t *testing.T) {
			raw, err := generateRefreshToken()
			if err != nil {
				t.Fatalf("generateRefreshToken: %v", err)
			}
			if err := tokens.Create(ctx, &db.RefreshToken{
				UserID:    user.ID,
				TokenHash: hashRefreshToken(raw),
				ExpiresAt: time.Now().Add(-time.Minute),
			}); err != nil {
				t.Fatalf("create refresh token: %v", err)
			}

			if _, err := p.RefreshToken(ctx, raw); !errors.Is(err, ErrTokenExpired) {
				t.Errorf("RefreshToken(expired) error = %v, want ErrTokenExpired", err)
			}
		})
	}
}

// TestRefreshToken_OIDCSessionDeadline checks that refreshing never extends an
// OIDC session: the deadline is copied to the rotated token, caps its expiry,
// and once passed the refresh is refused even though the token itself has
// not expired. A local session keeps no deadline.
func TestRefreshToken_OIDCSessionDeadline(t *testing.T) {
	if err := db.InitEncryption(bytes.Repeat([]byte("k"), 32)); err != nil {
		t.Fatalf("db.InitEncryption: %v", err)
	}
	gdb := dbtest.New(t)
	users := repositories.NewUserRepository(gdb)
	tokens := repositories.NewRefreshTokenRepository(gdb)
	jwtMgr, err := NewJWTManagerGenerated("arkeep-test")
	if err != nil {
		t.Fatalf("jwt: %v", err)
	}
	issuer := &tokenIssuer{userRepo: users, tokenRepo: tokens, jwtManager: jwtMgr}
	ctx := context.Background()

	user := &db.User{Email: "u@example.com", DisplayName: "U", Role: "user", IsActive: true}
	if err := users.Create(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}

	// storedToken returns the refresh token row behind a raw token.
	storedToken := func(t *testing.T, raw string) *db.RefreshToken {
		t.Helper()
		got, err := tokens.GetByHash(ctx, hashRefreshToken(raw))
		if err != nil {
			t.Fatalf("GetByHash: %v", err)
		}
		return got
	}

	t.Run("rotation keeps the deadline", func(t *testing.T) {
		deadline := time.Now().Add(2 * time.Hour).Truncate(time.Second)
		pair, err := issuer.issueTokenPair(ctx, user.ID, user.Email, user.Role, &deadline)
		if err != nil {
			t.Fatalf("issueTokenPair: %v", err)
		}
		if !pair.RefreshTokenExpiresAt.Equal(deadline) {
			t.Errorf("RefreshTokenExpiresAt = %v, want the session deadline %v", pair.RefreshTokenExpiresAt, deadline)
		}

		rotated, err := issuer.RefreshToken(ctx, pair.RefreshToken)
		if err != nil {
			t.Fatalf("RefreshToken: %v", err)
		}
		got := storedToken(t, rotated.RefreshToken)
		if got.SessionExpiresAt == nil || !got.SessionExpiresAt.Equal(deadline) {
			t.Errorf("rotated SessionExpiresAt = %v, want %v", got.SessionExpiresAt, deadline)
		}
		if !got.ExpiresAt.Equal(deadline) {
			t.Errorf("rotated ExpiresAt = %v, want %v", got.ExpiresAt, deadline)
		}
	})

	t.Run("refused past the deadline", func(t *testing.T) {
		raw, err := generateRefreshToken()
		if err != nil {
			t.Fatalf("generateRefreshToken: %v", err)
		}
		deadline := time.Now().Add(-time.Minute)
		if err := tokens.Create(ctx, &db.RefreshToken{
			UserID:           user.ID,
			TokenHash:        hashRefreshToken(raw),
			ExpiresAt:        time.Now().Add(time.Hour),
			SessionExpiresAt: &deadline,
		}); err != nil {
			t.Fatalf("create refresh token: %v", err)
		}
		if _, err := issuer.RefreshToken(ctx, raw); !errors.Is(err, ErrTokenExpired) {
			t.Errorf("RefreshToken(past deadline) error = %v, want ErrTokenExpired", err)
		}
	})

	t.Run("local session has no deadline", func(t *testing.T) {
		pair, err := issuer.issueTokenPair(ctx, user.ID, user.Email, user.Role, nil)
		if err != nil {
			t.Fatalf("issueTokenPair: %v", err)
		}
		got := storedToken(t, pair.RefreshToken)
		if got.SessionExpiresAt != nil {
			t.Errorf("SessionExpiresAt = %v, want nil", *got.SessionExpiresAt)
		}
		if want := time.Now().Add(refreshTokenDuration - time.Minute); got.ExpiresAt.Before(want) {
			t.Errorf("ExpiresAt = %v, want about %v from now", got.ExpiresAt, refreshTokenDuration)
		}
	})
}

// barrierRefreshTokens holds every GetByHash back until all the expected
// callers have read the token, so each of them has seen it as valid before any
// of them can consume it.
type barrierRefreshTokens struct {
	repositories.RefreshTokenRepository
	read *sync.WaitGroup
}

func (b *barrierRefreshTokens) GetByHash(ctx context.Context, hash string) (*db.RefreshToken, error) {
	token, err := b.RefreshTokenRepository.GetByHash(ctx, hash)
	b.read.Done()
	b.read.Wait()
	return token, err
}

// TestRefreshToken_ConcurrentUseIssuesOnePair checks that a refresh token is
// redeemed once even when several requests present it at the same time.
func TestRefreshToken_ConcurrentUseIssuesOnePair(t *testing.T) {
	if err := db.InitEncryption(bytes.Repeat([]byte("k"), 32)); err != nil {
		t.Fatalf("db.InitEncryption: %v", err)
	}
	gdb := dbtest.New(t)
	users := repositories.NewUserRepository(gdb)
	tokens := repositories.NewRefreshTokenRepository(gdb)
	jwtMgr, err := NewJWTManagerGenerated("arkeep-test")
	if err != nil {
		t.Fatalf("jwt: %v", err)
	}
	ctx := context.Background()

	user := &db.User{Email: "u@example.com", DisplayName: "U", Role: "user", IsActive: true}
	if err := users.Create(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}

	const requests = 4
	var read sync.WaitGroup
	read.Add(requests)
	issuer := &tokenIssuer{
		userRepo:   users,
		tokenRepo:  &barrierRefreshTokens{RefreshTokenRepository: tokens, read: &read},
		jwtManager: jwtMgr,
	}
	pair, err := issuer.issueTokenPair(ctx, user.ID, user.Email, user.Role, nil)
	if err != nil {
		t.Fatalf("issueTokenPair: %v", err)
	}

	errs := make([]error, requests)
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() { _, errs[i] = issuer.RefreshToken(ctx, pair.RefreshToken) })
	}
	wg.Wait()

	succeeded := 0
	for i, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case !errors.Is(err, ErrRefreshTokenNotFound):
			t.Errorf("request %d: error = %v, want ErrRefreshTokenNotFound", i, err)
		}
	}
	if succeeded != 1 {
		t.Errorf("%d of %d concurrent refreshes succeeded, want 1", succeeded, requests)
	}
	var active int64
	if err := gdb.Model(&db.RefreshToken{}).Where("user_id = ? AND revoked_at IS NULL", user.ID).Count(&active).Error; err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	if active != 1 {
		t.Errorf("user has %d active refresh tokens, want 1", active)
	}
}
