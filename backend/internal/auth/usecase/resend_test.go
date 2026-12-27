package usecase_test

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/romodevx/kontla/backend/internal/auth/domain"
	"github.com/romodevx/kontla/backend/internal/auth/usecase"
)

func newLimitedResend(signUps *fakeSignUps, outbox *fakeOutbox, system *fakeSystem, emails usecase.RateLimiter) *usecase.ResendVerification {
	return newKickedResend(signUps, outbox, system, emails, &fakeKicker{})
}

func newKickedResend(signUps *fakeSignUps, outbox *fakeOutbox, system *fakeSystem, emails usecase.RateLimiter, kicker usecase.DeliveryKicker) *usecase.ResendVerification {
	logger, _ := capturedLogs()
	return usecase.NewResendVerification(usecase.ResendDeps{
		System:  system,
		Clock:   fixedClock,
		Entropy: zeroReader{},
		Index:   &sha256Index{},
		Codes:   concatCodes{},
		SignUps: signUps,
		Outbox:  outbox,
		Emails:  emails,
		Kicker:  kicker,
		Logger:  logger,
	})
}

func TestResendVerification(t *testing.T) {
	tests := []struct {
		name     string
		outcome  usecase.CodeOutcome
		wantSent []queued
	}{
		{"a live pending sign-up gets a new code", usecase.CodeResent, []queued{{kind: "code", to: normalEmail, code: "000000", expiresAt: now.Add(usecase.CodeTTL), inUnit: true}}},
		{"no pending sign-up, verified email or cooldown: silent", usecase.CodeUnchanged, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			signUps, outbox := &fakeSignUps{resendOutcome: tt.outcome}, &fakeOutbox{}
			kicker := &fakeKicker{}

			require.NoError(t, newKickedResend(signUps, outbox, &fakeSystem{}, &fakeLimiter{limit: 100}, kicker).Execute(t.Context(), validEmail))

			require.Len(t, signUps.resends, 1)
			assert.Equal(t, emailHashOf(normalEmail), signUps.resends[0].emailHash)
			assert.Equal(t, codeHashOf(normalEmail, "000000"), signUps.resends[0].codeHash)
			assert.Equal(t, now.Add(usecase.CodeTTL), signUps.resends[0].expiresAt)
			assert.Equal(t, tt.wantSent, outbox.queued, "queued in the unit of work, never sent in the request")
			assert.Equal(t, 1, kicker.calls, "silent and email paths both kick")
		})
	}
}

func TestResendVerification_invalidEmail(t *testing.T) {
	system := &fakeSystem{}
	kicker := &fakeKicker{}

	err := newKickedResend(&fakeSignUps{}, &fakeOutbox{}, system, &fakeLimiter{limit: 100}, kicker).Execute(t.Context(), "not-an-email")

	require.ErrorIs(t, err, domain.ErrInvalidEmail)
	assert.Zero(t, system.calls)
	assert.Zero(t, kicker.calls)
}

func TestResendVerification_enqueueFailurePropagates(t *testing.T) {
	outbox := &fakeOutbox{err: errDB}
	kicker := &fakeKicker{}

	err := newKickedResend(&fakeSignUps{resendOutcome: usecase.CodeResent}, outbox, &fakeSystem{}, &fakeLimiter{limit: 100}, kicker).Execute(t.Context(), validEmail)

	require.ErrorIs(t, err, errDB)
	assert.Zero(t, kicker.calls)
}

func TestResendVerification_databaseErrorsPropagate(t *testing.T) {
	outbox := &fakeOutbox{}
	kicker := &fakeKicker{}

	err := newKickedResend(&fakeSignUps{err: errDB}, outbox, &fakeSystem{}, &fakeLimiter{limit: 100}, kicker).Execute(t.Context(), validEmail)

	require.ErrorIs(t, err, errDB)
	assert.Empty(t, outbox.queued)
	assert.Zero(t, kicker.calls)
}

func TestResendVerification_rateLimitedSuccessKicks(t *testing.T) {
	kicker := &fakeKicker{}
	uc := newKickedResend(&fakeSignUps{}, &fakeOutbox{}, &fakeSystem{}, &fakeLimiter{limit: 0}, kicker)

	require.NoError(t, uc.Execute(t.Context(), validEmail))
	assert.Equal(t, 1, kicker.calls)
}

func TestResendVerification_kickFailureDoesNotChangeSuccess(t *testing.T) {
	kicker := &fakeKicker{}
	uc := newKickedResend(&fakeSignUps{resendOutcome: usecase.CodeUnchanged}, &fakeOutbox{}, &fakeSystem{}, &fakeLimiter{limit: 100}, kicker)

	require.NoError(t, uc.Execute(t.Context(), validEmail))
	assert.Equal(t, 1, kicker.calls)
}

func TestResendVerification_kickIsBranchIndependentAndDoesNotLogSensitiveKickData(t *testing.T) {
	tests := []struct {
		name  string
		limit int
	}{
		{name: "normal path", limit: 100},
		{name: "rate limited silent path", limit: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs strings.Builder
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			kicker := &failingKicker{logger: logger}
			system := &fakeSystem{}
			uc := newKickedResend(&fakeSignUps{resendOutcome: usecase.CodeUnchanged}, &fakeOutbox{}, system, &fakeLimiter{limit: tt.limit}, kicker)

			require.NoError(t, uc.Execute(t.Context(), validEmail))

			assert.Equal(t, 1, kicker.calls)
			assert.True(t, kicker.hasDeadline)
			assert.False(t, kicker.inSystem, "kick must run after any unit of work")
			if tt.limit > 0 {
				assert.Equal(t, 1, system.calls)
			} else {
				assert.Zero(t, system.calls)
			}
			for _, secret := range []string{normalEmail, hexOf(emailHashOf(normalEmail)), "Bearer", "ya29."} {
				assert.NotContains(t, logs.String(), secret)
			}
		})
	}
}
