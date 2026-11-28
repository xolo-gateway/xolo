// Command seed generates a Xolo database populated with fake but coherent
// data, meant to be used as a fixture for end-to-end tests and load campaigns.
//
// The backend follows the DSN: a "postgres://" URL (or a libpq keyword string)
// targets PostgreSQL, anything else is a SQLite file path.
//
// The generated dataset is fully deterministic: identifiers, API token values
// and the usage history are derived from a fixed seed, so E2E assertions can
// target stable values (see cmd/seed/fixtures.go for the catalog).
//
// Usage:
//
//	go run ./cmd/seed -dsn e2e.sqlite -force
//	go run ./cmd/seed -dsn 'postgres://xolo:xolo@localhost:5432/xolo?sslmode=disable' -force
//	XOLO_STORAGE_DATABASE_DSN=e2e.sqlite XOLO_SECRET_KEY=$(cat e2e.sqlite.key) bin/server
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/pkg/errors"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	gormadapter "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/setup"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
)

func main() {
	var (
		dsn       = flag.String("dsn", "e2e.sqlite", "SQLite file path, or a postgres:// URL / libpq keyword string")
		secretKey = flag.String("secret-key", defaultSecretKey, "32-byte hex key used to encrypt provider API keys (must match XOLO_SECRET_KEY)")
		days      = flag.Int("days", 30, "number of days of usage history to generate")
		randSeed  = flag.Int64("seed", 20260731, "PRNG seed driving the usage history (same seed = same database)")
		force     = flag.Bool("force", false, "wipe the database first: delete the SQLite file (and its -wal/-shm siblings), or DROP the PostgreSQL public schema")
		verbose   = flag.Bool("verbose", false, "log every SQL statement")
	)
	flag.Parse()

	ctx := context.Background()

	if err := run(ctx, *dsn, *secretKey, *days, *randSeed, *force, *verbose); err != nil {
		fmt.Fprintf(os.Stderr, "seed: %+v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dsn, secretKey string, days int, randSeed int64, force, verbose bool) error {
	if len(secretKey) != 64 {
		return errors.Errorf("secret key must be a 32-byte hex string (64 chars), got %d chars", len(secretKey))
	}

	usePostgres := setup.IsPostgresDSN(dsn)

	// On SQLite the database is a file, so wiping it happens before opening.
	// On PostgreSQL the server is already there and the schema is dropped
	// after connecting, below.
	if !usePostgres {
		if force {
			if err := removeDatabaseFiles(dsn); err != nil {
				return errors.WithStack(err)
			}
		} else if exists(dsn) {
			return errors.Errorf("database %q already exists, use -force to overwrite it", dsn)
		}
	}

	logLevel := logger.Error
	if verbose {
		logLevel = logger.Info
	}

	var dialector gorm.Dialector
	if usePostgres {
		dialector = postgres.Open(dsn)
	} else {
		dialector = gormlite.Open(dsn)
	}

	db, err := gorm.Open(dialector, &gorm.Config{
		Logger: logger.Default.LogMode(logLevel),
	})
	if err != nil {
		return errors.WithStack(err)
	}

	internalDB, err := db.DB()
	if err != nil {
		return errors.WithStack(err)
	}
	// Seeding is single-threaded and inserts in dependency order; one
	// connection keeps SQLite happy and costs nothing on PostgreSQL.
	internalDB.SetMaxOpenConns(1)
	defer internalDB.Close()

	if usePostgres {
		if err := preparePostgres(db, force); err != nil {
			return errors.WithStack(err)
		}
	} else if err := db.Exec("PRAGMA journal_mode=wal; PRAGMA foreign_keys=on; PRAGMA busy_timeout=5000").Error; err != nil {
		return errors.WithStack(err)
	}

	// NewStore lazily runs the gormigrate migrations on its first query: issue a
	// trivial one so the schema exists before we insert anything directly.
	store := gormadapter.NewStore(db)
	if _, err := store.CountUsers(ctx, port.QueryUsersOptions{}); err != nil {
		return errors.Wrap(err, "could not migrate database schema")
	}

	s := &seeder{
		db:        db,
		store:     store,
		dsn:       dsn,
		secretKey: secretKey,
		days:      days,
		rand:      newRand(randSeed),
		// A source of its own, so that the timeline of the requests leaves
		// the history drawn from the main one exactly as it was.
		timelineRand: newRand(randSeed + 1),
	}

	if err := s.seed(ctx); err != nil {
		return errors.WithStack(err)
	}

	// Fold the WAL back into the main file so the fixture can be copied around
	// as a single artifact. PostgreSQL has no such notion.
	if !usePostgres {
		if err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
			return errors.WithStack(err)
		}
	}

	s.report()

	return nil
}

// preparePostgres wipes the target schema when force is set, and otherwise
// refuses to seed a database that already holds Xolo tables. Dropping the
// schema rather than the individual tables also clears the migration history,
// so the fixture is always rebuilt against the current schema.
func preparePostgres(db *gorm.DB, force bool) error {
	if !force {
		if db.Migrator().HasTable("users") {
			return errors.New("database already holds Xolo tables, use -force to wipe it")
		}
		return nil
	}

	if err := db.Exec("DROP SCHEMA public CASCADE").Error; err != nil {
		return errors.Wrap(err, "could not drop schema")
	}
	if err := db.Exec("CREATE SCHEMA public").Error; err != nil {
		return errors.Wrap(err, "could not recreate schema")
	}

	return nil
}

func removeDatabaseFiles(dsn string) error {
	base := dsn
	if idx := strings.IndexAny(dsn, "?"); idx >= 0 {
		base = dsn[:idx]
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(base + suffix); err != nil && !os.IsNotExist(err) {
			return errors.WithStack(err)
		}
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// report prints the catalog of the generated dataset: everything an E2E test
// needs to address the fixture (identifiers, credentials, volumes).
func (s *seeder) report() {
	logf("Base de données générée avec %d enregistrements d'usage sur %d jours.", s.usageRecords, s.days)
	logf("")
	logf("Organisations :")
	logf("  %-12s acme     Acme Corporation    EUR   actif    coût cumulé %s", orgAcme, formatCost(s.usageCost[orgAcme], "EUR"))
	logf("  %-12s globex   Globex Industries   USD   actif    coût cumulé %s", orgGlobex, formatCost(s.usageCost[orgGlobex], "USD"))
	logf("  %-12s initech  Initech             USD   inactif", orgInitech)
	logf("")
	logf("Utilisateurs (provider=local, subject=prénom) :")
	logf("  root@xolo.test    admin plateforme")
	logf("  alice@acme.test   propriétaire Acme")
	logf("  bob@acme.test     administrateur Acme")
	logf("  carol@acme.test   membre Acme + membre Globex")
	logf("  dave@acme.test    membre Acme + rôle « Analyste », quota journalier saturé")
	logf("  erin@globex.test  propriétaire Globex")
	logf("  frank@globex.test membre Globex, compte désactivé")
	logf("")
	logf("Jetons d'API (en clair) :")
	logf("  %-24s alice / acme", tokenAlice)
	logf("  %-24s carol / acme", tokenCarolAcme)
	logf("  %-24s carol / globex", tokenCarolGlobex)
	logf("  %-24s dave / acme (expiré)", tokenDaveExpired)
	logf("  %-24s erin / globex", tokenErin)
	logf("  %-24s application CI (acme)", tokenAppAcmeCI)
	logf("  %-24s application bot (globex, désactivée)", tokenAppGlobex)
	logf("")
	logf("Invitation utilisable : /join/inv-acme-open")
	logf("")
	logf("Lancement du serveur sur cette base :")
	logf("  XOLO_STORAGE_DATABASE_DSN=%s XOLO_SECRET_KEY=%s bin/server", s.dsn, s.secretKey)
}

func formatCost(microcents int64, currency string) string {
	return fmt.Sprintf("%.2f %s", float64(microcents)/1_000_000, currency)
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stdout, format+"\n", args...)
}
