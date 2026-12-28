package payment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
)

// MySQLRepository stores payments in MySQL (RDS in AWS).
// Same Repository interface as MemoryRepository, so the service and
// HTTP layers do not change. Selected in main when DB_HOST is set.
type MySQLRepository struct {
	db *sql.DB
}

// NewMySQLRepository opens the connection pool, pings MySQL, and creates
// the payments table if it does not exist yet.
func NewMySQLRepository(ctx context.Context, host string, port int, name, username, password string) (*MySQLRepository, error) {
	cfg := mysql.NewConfig()
	cfg.User = username
	cfg.Passwd = password
	cfg.Net = "tcp"
	cfg.Addr = fmt.Sprintf("%s:%d", host, port)
	cfg.DBName = name
	cfg.ParseTime = true
	cfg.Timeout = 5 * time.Second

	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, fmt.Errorf("open mysql: %w", err)
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping mysql %s:%d/%s: %w", host, port, name, err)
	}

	const schema = `CREATE TABLE IF NOT EXISTS payments (
		id VARCHAR(64) NOT NULL PRIMARY KEY,
		idempotency_key VARCHAR(128) NOT NULL UNIQUE,
		fingerprint CHAR(64) NOT NULL,
		sender_account_id VARCHAR(128) NOT NULL,
		receiver_account_id VARCHAR(128) NOT NULL,
		amount_minor BIGINT NOT NULL,
		currency CHAR(3) NOT NULL,
		description VARCHAR(255) NOT NULL DEFAULT '',
		status VARCHAR(32) NOT NULL,
		created_at DATETIME(6) NOT NULL,
		updated_at DATETIME(6) NOT NULL,
		INDEX idx_payments_created_at (created_at)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`
	if _, err := db.ExecContext(pingCtx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("create payments table: %w", err)
	}
	return &MySQLRepository{db: db}, nil
}

// Close releases the connection pool. Call on shutdown.
func (r *MySQLRepository) Close() error { return r.db.Close() }

const paymentColumns = "id, sender_account_id, receiver_account_id, amount_minor, currency, description, status, created_at, updated_at"

func scanPayment(row interface{ Scan(...any) error }) (Payment, error) {
	var p Payment
	var status string
	err := row.Scan(&p.ID, &p.SenderAccountID, &p.ReceiverAccount, &p.AmountMinor,
		&p.Currency, &p.Description, &status, &p.CreatedAt, &p.UpdatedAt)
	p.Status = Status(status)
	return p, err
}

func (r *MySQLRepository) CreateIdempotent(ctx context.Context, key, fingerprint string, p Payment) (Payment, bool, error) {
	_, err := r.db.ExecContext(ctx,
		"INSERT INTO payments (id, idempotency_key, fingerprint, sender_account_id, receiver_account_id, amount_minor, currency, description, status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		p.ID, key, fingerprint, p.SenderAccountID, p.ReceiverAccount, p.AmountMinor,
		p.Currency, p.Description, string(p.Status), p.CreatedAt, p.UpdatedAt)
	if err == nil {
		return p, true, nil
	}
	var myErr *mysql.MySQLError
	if !errors.As(err, &myErr) || myErr.Number != 1062 { // 1062 = duplicate entry
		return Payment{}, false, fmt.Errorf("insert payment: %w", err)
	}
	// Same idempotency key already stored: same payload = safe retry,
	// different payload = conflict.
	var storedFingerprint string
	row := r.db.QueryRowContext(ctx,
		"SELECT fingerprint, "+paymentColumns+" FROM payments WHERE idempotency_key = ?", key)
	var stored Payment
	var status string
	if err := row.Scan(&storedFingerprint, &stored.ID, &stored.SenderAccountID, &stored.ReceiverAccount,
		&stored.AmountMinor, &stored.Currency, &stored.Description, &status, &stored.CreatedAt, &stored.UpdatedAt); err != nil {
		return Payment{}, false, fmt.Errorf("load existing payment: %w", err)
	}
	stored.Status = Status(status)
	if storedFingerprint != fingerprint {
		return Payment{}, false, ErrIdempotencyConflict
	}
	return stored, false, nil
}

func (r *MySQLRepository) Get(ctx context.Context, id string) (Payment, error) {
	p, err := scanPayment(r.db.QueryRowContext(ctx,
		"SELECT "+paymentColumns+" FROM payments WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Payment{}, ErrNotFound
	}
	if err != nil {
		return Payment{}, fmt.Errorf("get payment: %w", err)
	}
	return p, nil
}

func (r *MySQLRepository) List(ctx context.Context, limit, offset int) ([]Payment, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM payments").Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count payments: %w", err)
	}
	rows, err := r.db.QueryContext(ctx,
		"SELECT "+paymentColumns+" FROM payments ORDER BY created_at DESC, id ASC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list payments: %w", err)
	}
	defer rows.Close()
	payments := []Payment{}
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan payment: %w", err)
		}
		payments = append(payments, p)
	}
	return payments, total, rows.Err()
}

func (r *MySQLRepository) Transition(ctx context.Context, id string, next Status) (Payment, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Payment{}, fmt.Errorf("begin transition: %w", err)
	}
	defer tx.Rollback()

	p, err := scanPayment(tx.QueryRowContext(ctx,
		"SELECT "+paymentColumns+" FROM payments WHERE id = ? FOR UPDATE", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Payment{}, ErrNotFound
	}
	if err != nil {
		return Payment{}, fmt.Errorf("load payment for transition: %w", err)
	}
	if !p.Status.CanTransitionTo(next) {
		return Payment{}, ErrInvalidTransition
	}
	p.Status = next
	p.UpdatedAt = time.Now().UTC()
	if _, err := tx.ExecContext(ctx,
		"UPDATE payments SET status = ?, updated_at = ? WHERE id = ?", string(next), p.UpdatedAt, id); err != nil {
		return Payment{}, fmt.Errorf("update payment status: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Payment{}, fmt.Errorf("commit transition: %w", err)
	}
	return p, nil
}
