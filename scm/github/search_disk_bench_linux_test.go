package github

import (
	"testing"

	"github.com/Suhaibinator/AgentFS/scm/snapshot"
)

func TestSearchDisk(t *testing.T) {
	runSearchBenchmark(t, func(t *testing.T, dir, domain string, config *snapshot.Config) func() {
		d, err := snapshot.NewDiskCache(dir, 16<<20)
		if err != nil {
			t.Fatal(err)
		}
		config.Disk, err = d.Scope(domain, "github")
		if err != nil {
			t.Fatal(err)
		}
		config.DiskError = func(err error) { t.Error(err) }
		return func() {
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
}
