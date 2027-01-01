package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"time"

	servermetrics "github.com/casapps/casai/src/server/metrics"
	"modernc.org/sqlite"
)

type metricsRef struct {
	mu      sync.RWMutex
	metrics *servermetrics.Metrics
}

func (reference *metricsRef) get() *servermetrics.Metrics {
	if reference == nil {
		return nil
	}
	reference.mu.RLock()
	defer reference.mu.RUnlock()
	return reference.metrics
}

func (reference *metricsRef) set(metrics *servermetrics.Metrics) {
	if reference == nil {
		return
	}
	reference.mu.Lock()
	reference.metrics = metrics
	reference.mu.Unlock()
}

type instrumentConnector struct {
	base    driver.Connector
	metrics *metricsRef
}

func (connector instrumentConnector) Connect(ctx context.Context) (driver.Conn, error) {
	connection, err := connector.base.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return instrumentConn{Conn: connection, metrics: connector.metrics}, nil
}

func (connector instrumentConnector) Driver() driver.Driver { return connector.base.Driver() }

type instrumentConn struct {
	driver.Conn
	metrics *metricsRef
}

func (connection instrumentConn) Prepare(query string) (driver.Stmt, error) {
	statement, err := connection.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	return instrumentStmt{Stmt: statement, query: query, metrics: connection.metrics}, nil
}

func (connection instrumentConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var statement driver.Stmt
	var err error
	if preparer, ok := connection.Conn.(driver.ConnPrepareContext); ok {
		statement, err = preparer.PrepareContext(ctx, query)
	} else {
		statement, err = connection.Conn.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return instrumentStmt{Stmt: statement, query: query, metrics: connection.metrics}, nil
}

func (connection instrumentConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := connection.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, options)
	}
	return nil, errors.New("database driver does not support context-aware transactions")
}

func (connection instrumentConn) ExecContext(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Result, error) {
	started := time.Now()
	result, err := connection.exec(ctx, query, arguments)
	if metrics := connection.metrics.get(); metrics != nil {
		metrics.RecordSQL(query, time.Since(started), err)
	}
	return result, err
}

func (connection instrumentConn) exec(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Result, error) {
	if executor, ok := connection.Conn.(driver.ExecerContext); ok {
		return executor.ExecContext(ctx, query, arguments)
	}
	statement, err := connection.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = statement.Close() }()
	if executor, ok := statement.(driver.StmtExecContext); ok {
		return executor.ExecContext(ctx, arguments)
	}
	return nil, driver.ErrSkip
}

func (connection instrumentConn) QueryContext(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Rows, error) {
	started := time.Now()
	rows, err := connection.query(ctx, query, arguments)
	if metrics := connection.metrics.get(); metrics != nil {
		metrics.RecordSQL(query, time.Since(started), err)
	}
	return rows, err
}

func (connection instrumentConn) query(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Rows, error) {
	if queryer, ok := connection.Conn.(driver.QueryerContext); ok {
		return queryer.QueryContext(ctx, query, arguments)
	}
	statement, err := connection.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = statement.Close() }()
	if queryer, ok := statement.(driver.StmtQueryContext); ok {
		return queryer.QueryContext(ctx, arguments)
	}
	return nil, driver.ErrSkip
}

func (connection instrumentConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := connection.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (connection instrumentConn) Ping(ctx context.Context) error {
	if pinger, ok := connection.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (connection instrumentConn) ResetSession(ctx context.Context) error {
	if resetter, ok := connection.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (connection instrumentConn) IsValid() bool {
	if validator, ok := connection.Conn.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

type instrumentStmt struct {
	driver.Stmt
	query   string
	metrics *metricsRef
}

func (statement instrumentStmt) Exec(arguments []driver.Value) (driver.Result, error) {
	return nil, driver.ErrSkip
}

func (statement instrumentStmt) Query(arguments []driver.Value) (driver.Rows, error) {
	return nil, driver.ErrSkip
}

func (statement instrumentStmt) ExecContext(ctx context.Context, arguments []driver.NamedValue) (driver.Result, error) {
	started := time.Now()
	var result driver.Result
	var err error
	if executor, ok := statement.Stmt.(driver.StmtExecContext); ok {
		result, err = executor.ExecContext(ctx, arguments)
	} else {
		err = driver.ErrSkip
	}
	if metrics := statement.metrics.get(); metrics != nil {
		metrics.RecordSQL(statement.query, time.Since(started), err)
	}
	return result, err
}

func (statement instrumentStmt) QueryContext(ctx context.Context, arguments []driver.NamedValue) (driver.Rows, error) {
	started := time.Now()
	var rows driver.Rows
	var err error
	if queryer, ok := statement.Stmt.(driver.StmtQueryContext); ok {
		rows, err = queryer.QueryContext(ctx, arguments)
	} else {
		err = driver.ErrSkip
	}
	if metrics := statement.metrics.get(); metrics != nil {
		metrics.RecordSQL(statement.query, time.Since(started), err)
	}
	return rows, err
}

func openInstrumentedSQLite(dsn string, metrics *metricsRef) (*sql.DB, error) {
	connector, err := sqlite.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(instrumentConnector{base: connector, metrics: metrics}), nil
}
