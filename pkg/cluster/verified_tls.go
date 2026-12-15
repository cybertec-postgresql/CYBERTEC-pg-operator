package cluster

import (
	"fmt"
	"strings"
)

func postgresTLSOptions(caFile string) string {
	if caFile == "" {
		return "sslmode=require"
	}

	caFile = strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(caFile)
	return fmt.Sprintf("sslmode=verify-full sslrootcert='%s'", caFile)
}
