package people

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // a fixed clock

func sara(t *testing.T) *Person {
	t.Helper()
	person, err := NewPerson("person-1", " Sara@Example.com ", "admin", testNow)
	require.NoError(t, err)
	return person
}

func TestNewPerson_NormalizesTheEmail(t *testing.T) {
	t.Parallel()
	person := sara(t)
	assert.Equal(t, "sara@example.com", person.Email())
	assert.True(t, person.Role().CanChange())
	assert.Equal(t, Invited, person.Status())
}

func TestNewPerson_ReportsEveryInvalidField(t *testing.T) {
	t.Parallel()
	for _, email := range []string{
		"", "sara", "Sara <sara@example.com>", "a@example.com, b@example.com", strings.Repeat("a", 250) + "@example.com",
	} {
		_, err := NewPerson("", email, "owner", testNow)
		require.ErrorIs(t, err, ErrMissingID)
		require.ErrorIs(t, err, ErrInvalidEmail, email)
		require.ErrorIs(t, err, ErrInvalidRole)
		_, err = SignUp("person-1", email, "hash", testNow)
		require.ErrorIs(t, err, ErrInvalidEmail, email)
	}
}

func TestSignUp_WaitsForAnAdmin(t *testing.T) {
	t.Parallel()
	person, err := SignUp("person-2", "omar@example.com", "hash", testNow)
	require.NoError(t, err)
	assert.Equal(t, Waiting, person.Status())
	require.ErrorIs(t, person.SignIn(false, testNow), ErrWrongPassword, "a stranger does not learn that they wait")
	require.ErrorIs(t, person.SignIn(true, testNow), ErrWaiting)
	require.NoError(t, person.ChangeRole(Member))
	assert.Equal(t, Active, person.Status())
	require.NoError(t, person.SignIn(true, testNow))
}

func TestPerson_TooManyWrongPasswordsLock(t *testing.T) {
	t.Parallel()
	person := sara(t)
	for range maxFailedSignIns - 1 {
		require.ErrorIs(t, person.SignIn(false, testNow), ErrWrongPassword)
	}
	require.NoError(t, person.SignIn(true, testNow), "the right one starts the count again")
	for range maxFailedSignIns {
		require.ErrorIs(t, person.SignIn(false, testNow), ErrWrongPassword)
	}
	require.ErrorIs(t, person.SignIn(true, testNow.Add(lockDuration-time.Second)), ErrLocked)
	require.NoError(t, person.SignIn(true, testNow.Add(lockDuration)))
}

func TestPerson_PasswordLinkWorksOnceAndLiftsALock(t *testing.T) {
	t.Parallel()
	person := sara(t)
	require.ErrorIs(t, person.ChoosePassword("hash", testNow), ErrLinkExpired, "no link is open")
	for range maxFailedSignIns {
		require.ErrorIs(t, person.SignIn(false, testNow), ErrWrongPassword)
	}
	require.NoError(t, person.OpenPasswordLink(PasswordLink{Hash: "link", ExpiresAt: testNow.Add(time.Hour)}))
	require.ErrorIs(t, person.ChoosePassword("hash", testNow.Add(time.Hour)), ErrLinkExpired)
	require.NoError(t, person.ChoosePassword("hash", testNow))
	assert.Equal(t, Active, person.Status())
	require.NoError(t, person.SignIn(true, testNow))
	require.ErrorIs(t, person.ChoosePassword("other", testNow), ErrLinkExpired)
}

func TestPerson_RemovedStaysRemovedAndKeepsNoPersonalData(t *testing.T) {
	t.Parallel()
	person := sara(t)
	require.NoError(t, person.OpenPasswordLink(PasswordLink{Hash: "link", ExpiresAt: testNow.Add(time.Hour)}))
	before := person.State()
	require.NoError(t, person.Remove(testNow))
	assert.Equal(t, State{
		ID: before.ID, Email: "removed person " + before.ID, Role: before.Role, AddedAt: before.AddedAt, RemovedAt: testNow,
	}, person.State())
	require.ErrorIs(t, person.Remove(testNow), ErrRemoved)
	require.ErrorIs(t, person.ChangeRole(Member), ErrRemoved)
	require.ErrorIs(t, person.SignIn(true, testNow), ErrRemoved)
	require.ErrorIs(t, person.OpenPasswordLink(PasswordLink{}), ErrRemoved)
}

func TestCheckPassword(t *testing.T) {
	t.Parallel()
	for _, good := range []string{
		"four words in a row", "Tr0ub4dor&3xyz", "ایک لمبا پاس ورڈ", strings.Repeat("abcdefgh", 16),
	} {
		require.NoError(t, CheckPassword("sara.khan@example.com", good), good)
	}
	for _, weak := range []string{
		"", "short-one-1", "aaaaaaaaaaaaaaaa", "121212121212", "Sara.Khan-2026!", strings.Repeat("abcdefgh", 16) + "i",
	} {
		require.ErrorIs(t, CheckPassword("sara.khan@example.com", weak), ErrWeakPassword, weak)
	}
}
