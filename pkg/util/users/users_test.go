package users

import (
	"testing"

	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/spec"
	"github.com/cybertec-postgresql/cybertec-pg-operator/pkg/util"
)

func TestUnchangedPasswordIsNotSetAgain(t *testing.T) {
	for _, encryption := range []string{"scram-sha-256", "md5"} {
		strategy := DefaultUserSyncStrategy{PasswordEncryption: encryption}
		user := spec.PgUser{Name: "u", Password: "secret"}
		stored := spec.PgUser{Name: "u", Password: util.NewEncryptor(encryption).PGUserPassword(user)}
		if reqs := strategy.ProduceSyncRequests(spec.PgUserMap{"u": stored}, spec.PgUserMap{"u": user}); len(reqs) != 0 {
			t.Errorf("%s: unexpected requests %v", encryption, reqs)
		}
		user.Password = "changed"
		reqs := strategy.ProduceSyncRequests(spec.PgUserMap{"u": stored}, spec.PgUserMap{"u": user})
		if len(reqs) != 1 || reqs[0].Kind != spec.PGsyncUserAlter ||
			!util.NewEncryptor(encryption).Matches(user, reqs[0].User.Password) {
			t.Errorf("%s: the changed password is not set: %v", encryption, reqs)
		}
	}
}

func TestQuoteParameterValue(t *testing.T) {
	for _, tt := range []struct{ name, value, want string }{
		{"log_statement", "", "''"},
		{"search_path", "", "''"},
		{"log_statement", "a", "'a'"},
		{"log_statement", "all", "'all'"},
		{"log_statement", "'all'", "'all'"},
		{"search_path", `'"$user", public'`, `"$user", public`},
		{"search_path", `'`, `'''`},
	} {
		if got := quoteParameterValue(tt.name, tt.value); got != tt.want {
			t.Errorf("%s = %q: got %s, want %s", tt.name, tt.value, got, tt.want)
		}
	}
}
