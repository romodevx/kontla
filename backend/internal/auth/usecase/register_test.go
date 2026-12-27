package usecase_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/romodevx/kontla/backend/internal/auth/domain"
	"github.com/romodevx/kontla/backend/internal/auth/usecase"
)

type registerEnv struct {
	uc       *usecase.Register
	system   *fakeSystem
	signUps  *fakeSignUps
	outbox   *fakeOutbox
	index    *sha256Index
	throttle *onceThrottle
	emails   *fakeLimiter
	logs     interface{ String() string }
	kicker   *fakeKicker
}

type failingKicker struct {
	logger      *slog.Logger
	calls       int
	hasDeadline bool
	inSystem    bool
}

func (f *failingKicker) Kick(ctx context.Context) {
	f.calls++
	_, f.hasDeadline = ctx.Deadline()
	f.inSystem = inSystem(ctx)
	f.logger.WarnContext(ctx, "auth delivery task kick failed", slog.String("stage", "cloud_tasks"))
}

func newRegisterEnv(signUps *fakeSignUps, legal fakeLegal) *registerEnv {
	logger, logs := capturedLogs()
	e := &registerEnv{
		system: &fakeSystem{}, signUps: signUps, outbox: &fakeOutbox{},
		index: &sha256Index{}, throttle: &onceThrottle{}, emails: &fakeLimiter{limit: 100}, logs: logs, kicker: &fakeKicker{},
	}
	e.uc = usecase.NewRegister(usecase.RegisterDeps{
		System:  e.system,
		Clock:   fixedClock,
		Entropy: zeroReader{},
		Index:   e.index,
		Codes:   concatCodes{},
		Legal:   legal,
		SignUps: signUps,
		Outbox:  e.outbox,
		Notices: e.throttle,
		Emails:  e.emails,
		Kicker:  e.kicker,
		Logger:  logger,
	})
	return e
}

func validRegistration() usecase.RegisterInput {
	return usecase.RegisterInput{
		Email: validEmail,
		AcceptedDocuments: []domain.DocumentVersion{
			{Kind: domain.DocumentPrivacyIntegral, Version: "v1"},
			{Kind: domain.DocumentTerms, Version: "v1"},
		},
	}
}

func TestRegister_newEmailStartsASignUpAndSendsTheCode(t *testing.T) {
	e := newRegisterEnv(&fakeSignUps{startOutcome: usecase.CodeStarted}, currentDocs)

	require.NoError(t, e.uc.Execute(t.Context(), validRegistration()))

	require.Len(t, e.signUps.starts, 1)
	got := e.signUps.starts[0]
	assert.Equal(t, emailHashOf(normalEmail), got.emailHash, "keyed on the normalized email")
	assert.Equal(t, codeHashOf(normalEmail, "000000"), got.codeHash, "HMAC of the drawn code, never the code")
	assert.Equal(t, now.Add(usecase.CodeTTL), got.expiresAt)
	assert.Equal(t, usecase.PendingSignUp{
		Documents: []domain.DocumentVersion{
			{Kind: domain.DocumentPrivacyIntegral, Version: "v1"},
			{Kind: domain.DocumentTerms, Version: "v1"},
		},
		AcceptedAt: now,
	}, got.pending)
	assert.Equal(t, []queued{{kind: "code", to: normalEmail, code: "000000", expiresAt: now.Add(usecase.CodeTTL), inUnit: true}},
		e.outbox.queued, "queued in the sign-up's own unit of work, deliverable while the code lives")
	assert.Equal(t, 1, e.system.calls, "one unit of work")
	assert.Equal(t, 1, e.kicker.calls, "kick after the unit of work succeeds")
	assert.False(t, e.kicker.inSystem, "kick runs after the unit of work returns")
	assert.True(t, e.kicker.hasDeadline)
	assert.LessOrEqual(t, time.Until(e.kicker.deadline), 1500*time.Millisecond)
}

func TestRegister_kickIsBranchIndependentAndDoesNotLogSensitiveKickData(t *testing.T) {
	tests := []struct {
		name    string
		signUps *fakeSignUps
	}{
		{name: "new address", signUps: &fakeSignUps{startOutcome: usecase.CodeStarted}},
		{name: "verified address", signUps: &fakeSignUps{existing: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs strings.Builder
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			e := newRegisterEnv(tt.signUps, currentDocs)
			kicker := &failingKicker{logger: logger}
			e.uc = usecase.NewRegister(usecase.RegisterDeps{
				System: e.system, Clock: fixedClock, Entropy: zeroReader{}, Index: e.index,
				Codes: concatCodes{}, Legal: currentDocs, SignUps: tt.signUps, Outbox: e.outbox,
				Notices: e.throttle, Emails: e.emails,
				Kicker: kicker, Logger: logger,
			})

			require.NoError(t, e.uc.Execute(t.Context(), validRegistration()))

			assert.Equal(t, 1, e.system.calls)
			assert.Equal(t, 1, kicker.calls, "the post-unit-of-work kick runs once on every successful branch")
			assert.True(t, kicker.hasDeadline)
			assert.False(t, kicker.inSystem)
			for _, secret := range []string{normalEmail, hexOf(emailHashOf(normalEmail)), "Bearer", "ya29."} {
				assert.NotContains(t, logs.String(), secret)
			}
		})
	}
}

// D7: a live pending sign-up turns register into a resend; the store decides
// (it never replaces a live payload) and the use case only sends what it was
// told to send.
func TestRegister_livePendingSignUpBehavesLikeAResend(t *testing.T) {
	tests := []struct {
		name     string
		outcome  usecase.CodeOutcome
		wantSent int
	}{
		{"outside the cooldown: a new code is sent", usecase.CodeResent, 1},
		{"inside the cooldown: silent, nothing sent", usecase.CodeUnchanged, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newRegisterEnv(&fakeSignUps{startOutcome: tt.outcome}, currentDocs)

			require.NoError(t, e.uc.Execute(t.Context(), validRegistration()))

			assert.Len(t, e.outbox.queued, tt.wantSent)
			assert.Equal(t, 1, e.kicker.calls, "silent and email paths both kick")
		})
	}
}

// D3 + no enumeration: a verified email answers like any other, creates no
// code and notifies the owner at most once per throttle window. Register
// hashes no password on any path (D8), so no branch pays for argon2.
func TestRegister_verifiedEmailNotifiesTheOwnerOnce(t *testing.T) {
	e := newRegisterEnv(&fakeSignUps{existing: true}, currentDocs)

	require.NoError(t, e.uc.Execute(t.Context(), validRegistration()))
	require.NoError(t, e.uc.Execute(t.Context(), validRegistration()))

	assert.Empty(t, e.signUps.starts, "no pending sign-up is created")
	assert.Equal(t, []queued{{kind: "notice", to: normalEmail, expiresAt: now.Add(usecase.CodeTTL), inUnit: true}},
		e.outbox.queued, "one notice per window")
	assert.True(t, e.throttle.seen[hexOf(emailHashOf(normalEmail))], "throttled per email hash, never per email")
	assert.Equal(t, 2, e.kicker.calls, "even the throttled silent success kicks")
}

func TestRegister_rejectsInvalidInputBeforeTheDatabase(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*usecase.RegisterInput)
		wantErr error
	}{
		{"email", func(in *usecase.RegisterInput) { in.Email = "ana@localhost" }, domain.ErrInvalidEmail},
		{"no terms", func(in *usecase.RegisterInput) { in.AcceptedDocuments = in.AcceptedDocuments[:1] }, domain.ErrDocumentMissing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newRegisterEnv(&fakeSignUps{startOutcome: usecase.CodeStarted}, currentDocs)
			in := validRegistration()
			tt.mutate(&in)

			err := e.uc.Execute(t.Context(), in)

			require.ErrorIs(t, err, tt.wantErr)
			assert.Zero(t, e.system.calls, "no unit of work")
			assert.Empty(t, e.outbox.queued)
			assert.Zero(t, e.kicker.calls, "validation errors do not kick")
		})
	}
}

func TestRegister_rateLimitedDoesNotKick(t *testing.T) {
	e := newRegisterEnv(&fakeSignUps{startOutcome: usecase.CodeStarted}, currentDocs)
	e.emails = &fakeLimiter{limit: 0}
	e.uc = usecase.NewRegister(usecase.RegisterDeps{
		System: e.system, Clock: fixedClock, Entropy: zeroReader{}, Index: e.index,
		Codes: concatCodes{}, Legal: currentDocs, SignUps: e.signUps, Outbox: e.outbox,
		Notices: e.throttle, Emails: e.emails, Kicker: e.kicker,
	})

	err := e.uc.Execute(t.Context(), validRegistration())

	var limited *usecase.RateLimitedError
	require.ErrorAs(t, err, &limited)
	assert.Zero(t, e.system.calls)
	assert.Zero(t, e.kicker.calls, "429 path does not kick")
}

func TestRegister_staleDocumentVersionIsRejectedForEveryEmail(t *testing.T) {
	for _, existing := range []bool{false, true} {
		e := newRegisterEnv(&fakeSignUps{existing: existing, startOutcome: usecase.CodeStarted},
			fakeLegal{current: map[domain.DocumentKind]string{domain.DocumentTerms: "v2", domain.DocumentPrivacyIntegral: "v1"}})

		err := e.uc.Execute(t.Context(), validRegistration())

		require.ErrorIs(t, err, domain.ErrDocumentNotCurrent, "existing=%v answers the same", existing)
		assert.Empty(t, e.signUps.starts)
		assert.Empty(t, e.outbox.queued)
	}
}

// A failed enqueue is a server fault like any other database error: the unit of
// work rolls back with it, so no sign-up exists without its email.
func TestRegister_enqueueFailureRollsBack(t *testing.T) {
	e := newRegisterEnv(&fakeSignUps{startOutcome: usecase.CodeStarted}, currentDocs)
	e.outbox.err = errDB

	require.ErrorIs(t, e.uc.Execute(t.Context(), validRegistration()), errDB)
	assert.Zero(t, e.kicker.calls, "failed unit of work must not kick")
}

// Enumeration by timing (MODULE-auth §4): the request never talks to an email
// provider. A new email, a live pending sign-up and a verified account all do
// the same work: one unit of work that queues at most one email, and Register
// has no EmailSender to call (the worker delivers). Asserted on the calls, not
// on wall time, so the test is deterministic.
func TestRegister_sameWorkForEveryEmailState(t *testing.T) {
	tests := []struct {
		name    string
		signUps *fakeSignUps
		kind    string
	}{
		{"new email", &fakeSignUps{startOutcome: usecase.CodeStarted}, "code"},
		{"live pending sign-up", &fakeSignUps{startOutcome: usecase.CodeResent}, "code"},
		{"verified account", &fakeSignUps{existing: true}, "notice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newRegisterEnv(tt.signUps, currentDocs)

			require.NoError(t, e.uc.Execute(t.Context(), validRegistration()))

			assert.Equal(t, 1, e.system.calls)
			require.Len(t, e.outbox.queued, 1)
			assert.Equal(t, tt.kind, e.outbox.queued[0].kind)
			assert.True(t, e.outbox.queued[0].inUnit, "queued, not sent: inside the unit of work")
		})
	}
}

func TestRegister_databaseErrorsPropagate(t *testing.T) {
	e := newRegisterEnv(&fakeSignUps{err: errDB}, currentDocs)

	err := e.uc.Execute(t.Context(), validRegistration())

	require.ErrorIs(t, err, errDB)
	assert.Empty(t, e.outbox.queued)
	assert.Zero(t, e.kicker.calls)
}

func TestRegister_legalCatalogErrorsPropagate(t *testing.T) {
	e := newRegisterEnv(&fakeSignUps{}, fakeLegal{err: errDB})

	require.ErrorIs(t, e.uc.Execute(t.Context(), validRegistration()), errDB)
	assert.Zero(t, e.kicker.calls)
}

func TestRegister_kickerDoesNotChangeSuccess(t *testing.T) {
	e := newRegisterEnv(&fakeSignUps{startOutcome: usecase.CodeUnchanged}, currentDocs)

	require.NoError(t, e.uc.Execute(t.Context(), validRegistration()))
	assert.Equal(t, 1, e.kicker.calls)
}

func TestRegister_slowKickIsBoundedAndDoesNotChangeSuccess(t *testing.T) {
	e := newRegisterEnv(&fakeSignUps{startOutcome: usecase.CodeUnchanged}, currentDocs)
	e.kicker.waitForCancel = true

	require.NoError(t, e.uc.Execute(t.Context(), validRegistration()))
	assert.Equal(t, 1, e.kicker.calls)
}

func TestRegister_kickSurvivesClientCancellationAfterCommit(t *testing.T) {
	e := newRegisterEnv(&fakeSignUps{startOutcome: usecase.CodeUnchanged}, currentDocs)
	ctx, cancel := context.WithCancel(t.Context())
	e.system.after = cancel

	require.NoError(t, e.uc.Execute(ctx, validRegistration()))
	assert.Equal(t, 1, e.kicker.calls)
	assert.NoError(t, e.kicker.ctxErr)
}
