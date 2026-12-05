package snapshot_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
)

type withoutTags struct{ scm.Provider }

func TestSnapshotForwardsTags(t *testing.T) {
	ctx := context.Background()
	memory := scm.NewMemory()
	id, err := memory.Seed("r", "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := memory.CreateTag("r", "v1", id); err != nil {
		t.Fatal(err)
	}
	config := snapshot.Config{
		Authorize: func(context.Context, string) error { return nil },
		FetchArchive: func(context.Context, string, string) (snapshot.Archive, error) {
			return snapshot.Archive{}, errors.ErrUnsupported
		},
	}
	tags, err := scm.ListTags(ctx, snapshot.New(memory, config), "r")
	if err != nil || !slices.Equal(tags, []scm.Tag{{Name: "v1", Commit: id}}) {
		t.Fatalf("Tags = %v, %v", tags, err)
	}
	if _, err := scm.ListTags(ctx, snapshot.New(withoutTags{memory}, config), "r"); !errors.Is(err, scm.ErrUnsupported) {
		t.Fatalf("Tags without a lister: %v", err)
	}
}
