//go:build integration

package repository

import "testing"

func TestUsageExportPostgresIntegration(t *testing.T) {
	testUsageExportPostgres(t, integrationDSN)
}

func TestUsageExportAccessPostgresIntegration(t *testing.T) {
	testUsageExportAccessPostgres(t, integrationDSN)
}
