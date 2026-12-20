package gorm

import "gorm.io/gorm"

const tenantSettingsMigrationID = "202612200002"

// migrateTenantSettings creates the table of the tenant settings: every
// tenant starts with the defaults.
func migrateTenantSettings(tx *gorm.DB) error {
	return tx.AutoMigrate(&TenantSettings{})
}

func rollbackTenantSettings(tx *gorm.DB) error {
	return tx.Migrator().DropTable(&TenantSettings{})
}
