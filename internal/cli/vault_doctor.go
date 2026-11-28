package cli

import "icaro/internal/app"

func init() { extraDoctorChecks = append(extraDoctorChecks, app.VaultChecks) }
