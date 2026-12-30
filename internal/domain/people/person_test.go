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

func saraAccount(subject string) SignedInAccount {
	return SignedInAccount{
		Issuer: "https://login.example.com", Subject: subject, Email: "SARA@example.com", EmailVerified: true,
	}
}

func TestNewPerson_NormalizesTheEmail(t *testing.T) {
	t.Parallel()
	person := sara(t)
	assert.Equal(t, "sara@example.com", person.Email())
	assert.True(t, person.Role().CanChange())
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
	}
}

func TestRole_OnlyAnAdminMayChangeThings(t *testing.T) {
	t.Parallel()
	assert.True(t, Admin.CanChange())
	assert.False(t, Approver.CanChange())
	assert.False(t, Member.CanChange())
	assert.False(t, Role("").CanChange())
}

func TestPerson_SignIn(t *testing.T) {
	t.Parallel()
	person := sara(t)
	unverified := saraAccount("account-1")
	unverified.EmailVerified = false
	require.ErrorIs(t, person.SignIn(unverified), ErrEmailUnverified)
	otherEmail := saraAccount("account-1")
	otherEmail.Email = "omar@example.com"
	require.ErrorIs(t, person.SignIn(otherEmail), ErrEmailUnverified)

	require.NoError(t, person.SignIn(saraAccount("account-1")))
	require.NoError(t, person.SignIn(unverified), "the account counts now, not the email")
	require.NoError(t, person.SignIn(otherEmail), "an email changed at the company login")
	require.ErrorIs(t, person.SignIn(saraAccount("account-2")), ErrOtherAccount, "a new account with an old email")
}

func TestPerson_RemovedStaysRemoved(t *testing.T) {
	t.Parallel()
	person := sara(t)
	require.NoError(t, person.SignIn(saraAccount("account-1")))
	require.NoError(t, person.Remove(testNow))
	require.ErrorIs(t, person.Remove(testNow), ErrRemoved)
	require.ErrorIs(t, person.ChangeRole(Member), ErrRemoved)
	require.ErrorIs(t, person.SignIn(saraAccount("account-1")), ErrRemoved)
}
