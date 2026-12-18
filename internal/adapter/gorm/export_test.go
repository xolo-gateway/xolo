package gorm

// LockProvisioningFeed exposes the publication lock to the external tests,
// which assert that the session registry never waits on it.
var LockProvisioningFeed = lockProvisioningFeed

// SetInventoryBatchSize shrinks the export pages so that tests cross page
// boundaries; it returns the restoring function.
func SetInventoryBatchSize(n int) func() {
	previous := inventoryBatchSize
	inventoryBatchSize = n
	return func() { inventoryBatchSize = previous }
}

// MigratePerformanceRollups and RollbackPerformanceRollups expose the
// migration of the performance rollups to the tests.
var (
	MigratePerformanceRollups  = migratePerformanceRollups
	RollbackPerformanceRollups = rollbackPerformanceRollups
)

// MigrateBusinessProjections exposes the business backfill to the tests.
var MigrateBusinessProjections = migrateBusinessProjections

// MigrateTeams exposes the teams migration to the tests.
var MigrateTeams = migrateTeams

// MigrateTeamContract exposes the team contract migration to the tests.
var MigrateTeamContract = migrateTeamContract

// LegacyRoleModel is the model grant a role carried before teams.
type LegacyRoleModel = legacyRoleModel

// MigratePipelineReferences exposes the cleanup of the references deleted
// virtual models and middlewares left to the tests.
var MigratePipelineReferences = migratePipelineReferences

// TeamModelGrantRow and TeamMiddlewareRow expose the team rows to the tests,
// which write the references a deletion used to leave.
type (
	TeamModelGrantRow = TeamModelGrant
	TeamMiddlewareRow = TeamMiddleware
)

// MigrateThroughputCheck exposes the marking of the models with a single
// throughput to the tests.
var MigrateThroughputCheck = migrateThroughputCheck
