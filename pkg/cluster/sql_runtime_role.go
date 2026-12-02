package cluster

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

const sqlRoleCheckTimeout = 10 * time.Second

type sqlRoleQuerier interface {
	QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}

func physicalSQLStandby(db sqlRoleQuerier) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sqlRoleCheckTimeout)
	defer cancel()

	var recovery bool
	if err := db.QueryRowContext(ctx, "SELECT pg_is_in_recovery()").Scan(&recovery); err != nil {
		return false, fmt.Errorf("could not verify SQL recovery state: %w", err)
	}
	return recovery, nil
}

func (c *Cluster) shouldReconcileDatabaseObjects() bool {
	return !c.databaseAccessDisabled() && c.getNumberOfInstances(&c.Spec) > 0 &&
		c.Spec.StandbyCluster == nil && !c.restoreInProgress()
}

// Check the database role again on each pass. An external coordinator can put
// the cluster in recovery without setting spec.standby.
func (c *Cluster) sqlWritesAllowed() bool {
	if err := c.initDbConn(); err != nil {
		c.logger.Warningf("could not connect to check SQL role, skipping database object writes: %v", err)
		return false
	}
	defer c.closeDbConn()

	return c.sqlRoleAllowsWrites(c.pgDb, "database object writes")
}

func (c *Cluster) sqlRoleAllowsWrites(db sqlRoleQuerier, operation string) bool {
	standby, err := physicalSQLStandby(db)
	if err != nil {
		c.logger.Warningf("skipping %s: %v", operation, err)
		return false
	}
	if standby {
		c.logger.Infof("physical SQL standby detected, skipping %s", operation)
	}
	return !standby
}

func (c *Cluster) execOnPrimary(db *sql.DB, statement, operation string) (bool, error) {
	// Keep the bad-connection retries that DB.Exec provides. Check the role
	// again before sending the write on a replacement connection.
	const maxAttempts = 3
	for attempt := 1; ; attempt++ {
		written, err := c.execOnPrimarySession(db, statement, operation)
		if !errors.Is(err, driver.ErrBadConn) || attempt == maxAttempts {
			return written, err
		}
	}
}

func (c *Cluster) execOnPrimarySession(db *sql.DB, statement, operation string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sqlRoleCheckTimeout)
	conn, err := db.Conn(ctx)
	cancel()
	if err != nil {
		c.logger.Warningf("could not connect to check SQL role, skipping %s: %v", operation, err)
		return false, nil
	}
	defer conn.Close()

	// Use the same session for the role check and the write.
	if !c.sqlRoleAllowsWrites(conn, operation) {
		return false, nil
	}
	if _, err := conn.ExecContext(context.Background(), statement); err != nil {
		return false, err
	}
	return true, nil
}
