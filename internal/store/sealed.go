package store

import "context"

// sealedTables hold values sealed with the master key.
var sealedTables = []string{"secrets", "vault_entries", "remote_hosts", "user_totp"}

// SealedValues counts the values sealed with the master key (secrets,
// vault entries, remote host tokens, TOTP secrets). Loading the key uses it to refuse
// creating a new key while the database still depends on the old one. A
// table a pending migration has yet to create counts as empty, so it
// works on a database that was never migrated.
func (s *Store) SealedValues(ctx context.Context) (int, error) {
	total := 0
	for _, t := range sealedTables {
		ok, err := s.tableExists(ctx, t)
		if err != nil {
			return 0, err
		}
		if !ok {
			continue
		}
		var n int
		if err := s.queryRow(ctx, `SELECT COUNT(*) FROM `+t).Scan(&n); err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}
