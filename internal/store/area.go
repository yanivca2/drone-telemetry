package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Box is an area on the map: longitudes and latitudes, inclusive.
type Box struct {
	MinLon, MinLat, MaxLon, MaxLat float64
}

// dronesInBox reads each drone's latest position through the GiST index on
// drones.location (data layer design, "Area search"). point is (lon, lat).
const dronesInBox = `SELECT drone_id FROM drones
	WHERE location <@ box(point($1, $2), point($3, $4))
	ORDER BY drone_id`

// DronesInBox returns the IDs of the drones whose latest known position is
// inside b. Positions are at most DRONE_ROW_INTERVAL old.
func DronesInBox(ctx context.Context, pool *pgxpool.Pool, b Box) ([]string, error) {
	// A failed Query returns rows that carry its error, which CollectRows reports.
	rows, _ := pool.Query(ctx, dronesInBox, b.MinLon, b.MinLat, b.MaxLon, b.MaxLat) //nolint:errcheck // see above
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("store: drones in area: %w", err)
	}
	return ids, nil
}
