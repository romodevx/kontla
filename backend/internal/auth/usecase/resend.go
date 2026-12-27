package usecase

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"

	"github.com/romodevx/kontla/backend/internal/auth/domain"
	"github.com/romodevx/kontla/backend/internal/platform/clock"
	"github.com/romodevx/kontla/backend/internal/platform/tx"
)

// ResendDeps are the ports ResendVerification needs.
type ResendDeps struct {
	System  tx.SystemManager
	Clock   clock.Clock
	Entropy io.Reader
	Index   EmailIndex
	Codes   CodeHasher
	SignUps CodeResender
	// Outbox queues the new code in the resend's unit of work.
	Outbox EmailOutbox
	// Emails is register's per-email budget (D7: one budget for both).
	// Required. Out of budget, resend stays silent like its cooldown.
	Emails RateLimiter
	// Kicker wakes the outbox worker after the transaction commits.
	Kicker DeliveryKicker
	Logger *slog.Logger
}

// ResendVerification queues a new code for a live pending sign-up (US-A1c,
// D2). It succeeds the same way whether a code was sent or not: no pending
// sign-up, an expired one, a verified email and the 60 s cooldown are silent.
type ResendVerification struct {
	deps ResendDeps
}

// NewResendVerification builds the use case. It panics without deps.Emails.
func NewResendVerification(deps ResendDeps) *ResendVerification {
	if deps.Emails == nil {
		panic("auth: NewResendVerification needs an Emails RateLimiter")
	}
	if deps.Kicker == nil {
		panic("auth: NewResendVerification needs a DeliveryKicker")
	}
	return &ResendVerification{deps: deps}
}

// Execute resends the code. Only a malformed email (domain.ErrInvalidEmail)
// is a client error.
func (uc *ResendVerification) Execute(ctx context.Context, rawEmail string) error {
	email, err := domain.NewEmail(rawEmail)
	if err != nil {
		return err
	}
	emailHash, err := hashEmail(uc.deps.Index, email)
	if err != nil {
		return err
	}
	allowed, _, err := uc.deps.Emails.Take(ctx, hex.EncodeToString(emailHash))
	if err != nil {
		return fmt.Errorf("auth: sign-up budget: %w", err)
	}
	if !allowed {
		uc.kick(ctx)
		return nil // silent, like the cooldown: not an oracle (US-A1c)
	}
	issued, err := issueCode(uc.deps.Entropy, uc.deps.Codes, emailHash)
	if err != nil {
		return err
	}
	now := uc.deps.Clock.Now()
	err = uc.deps.System.System(ctx, func(ctx context.Context) error {
		outcome, err := uc.deps.SignUps.Resend(ctx, emailHash, issued.hash, now.Add(CodeTTL))
		if err != nil {
			return fmt.Errorf("auth: resend code: %w", err)
		}
		if outcome == CodeUnchanged {
			return nil
		}
		return enqueue(ctx, uc.deps.Outbox, OutboundEmail{Kind: EmailVerificationCode, To: email, Code: issued.code}, now)
	})
	if err != nil {
		return err
	}
	uc.kick(ctx)
	return nil
}

func (uc *ResendVerification) kick(ctx context.Context) {
	kickCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deliveryKickTimeout)
	defer cancel()
	uc.deps.Kicker.Kick(kickCtx)
}
