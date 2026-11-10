package tenant

import "github.com/jackc/pgx/v5/pgtype"

// pgxTime adalah timestamptz yang boleh NULL.
type pgxTime = pgtype.Timestamptz
