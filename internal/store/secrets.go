package store

import "context"

// SecretName は登録した秘密情報のオリジンと名前。値は持たない。
type SecretName struct {
	Origin string `json:"origin"`
	Name   string `json:"name"`
}

// SecretNames は登録した秘密情報をオリジンと名前の順に返す。
func (s *Store) SecretNames(ctx context.Context) ([]SecretName, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT origin, name FROM secrets ORDER BY origin, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SecretName{}
	for rows.Next() {
		var n SecretName
		if err := rows.Scan(&n.Origin, &n.Name); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// AddSecretName は秘密情報を登録したことを置く。
func (s *Store) AddSecretName(ctx context.Context, n SecretName) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO secrets (origin, name) VALUES (?, ?)`, n.Origin, n.Name)
	return err
}

// DeleteSecretName は秘密情報を登録したことを消す。
func (s *Store) DeleteSecretName(ctx context.Context, n SecretName) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM secrets WHERE origin = ? AND name = ?`, n.Origin, n.Name)
	return err
}
