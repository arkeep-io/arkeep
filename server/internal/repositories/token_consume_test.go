package repositories

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

func TestPasswordResetTokenRepository_ConsumeOnce(t *testing.T) {
	gdb := newTestDB(t)
	repo := NewPasswordResetTokenRepository(gdb)
	ctx := context.Background()
	user := newTwoFactorUser(t, gdb)

	token := &db.PasswordResetToken{UserID: user.ID, TokenHash: "hash-a", ExpiresAt: time.Now().Add(time.Hour)}
	if err := repo.Create(ctx, token); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := repo.Consume(ctx, token.ID); err != nil {
		t.Fatalf("first Consume: %v", err)
	}
	if err := repo.Consume(ctx, token.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Consume = %v, want ErrNotFound", err)
	}
	if _, err := repo.GetUnusedByHash(ctx, "hash-a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetUnusedByHash after Consume = %v, want ErrNotFound", err)
	}
}

func TestRefreshTokenRepository_Consume(t *testing.T) {
	gdb := newTestDB(t)
	repo := NewRefreshTokenRepository(gdb)
	ctx := context.Background()
	user := newTwoFactorUser(t, gdb)
	create := func(t *testing.T, hash string) *db.RefreshToken {
		t.Helper()
		token := &db.RefreshToken{UserID: user.ID, TokenHash: hash, ExpiresAt: time.Now().Add(time.Hour)}
		if err := repo.Create(ctx, token); err != nil {
			t.Fatalf("Create: %v", err)
		}
		return token
	}

	t.Run("only once", func(t *testing.T) {
		token := create(t, "hash-a")
		if err := repo.Consume(ctx, token.ID); err != nil {
			t.Fatalf("first Consume: %v", err)
		}
		if err := repo.Consume(ctx, token.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("second Consume = %v, want ErrNotFound", err)
		}
	})

	t.Run("not once revoked", func(t *testing.T) {
		token := create(t, "hash-b")
		if err := repo.RevokeAllForUser(ctx, user.ID); err != nil {
			t.Fatalf("RevokeAllForUser: %v", err)
		}
		if err := repo.Consume(ctx, token.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("Consume of a revoked token = %v, want ErrNotFound", err)
		}
	})
}
