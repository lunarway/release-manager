package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/lunarway/release-manager/internal/tracing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBloblessMirrorFetchesOnlySelectedArtifacts(t *testing.T) {
	ctx := context.Background()
	seed, origin := newConfigOrigin(t)
	const artifactPath = "prod/releases/prod/svc/artifact.json"
	commitHistoryFile(t, seed, artifactPath, `{"id":"first"}`, "[prod/svc] release first by test@example.com")
	first := revParse(t, seed, "HEAD:"+artifactPath)
	commitHistoryFile(t, seed, artifactPath, `{"id":"second"}`, "[prod/svc] release second by test@example.com")
	second := revParse(t, seed, "HEAD:"+artifactPath)
	commitHistoryFile(t, seed, artifactPath, `{"id":"current"}`, "[prod/svc] release current by test@example.com")
	runGit(t, seed, "push", "origin", "master")

	s := &Service{Tracer: tracing.NewNoop(), ArtifactFileName: "artifact.json", ConfigRepoURL: origin}
	closeMirror, err := s.InitMasterRepo(ctx)
	require.NoError(t, err)
	defer closeMirror(ctx)
	mirror := s.MasterPath()
	assert.False(t, hasLocalGitObject(t, mirror, first))
	assert.False(t, hasLocalGitObject(t, mirror, second))

	// Sync materializes the new tip but not files from intermediate commits.
	commitHistoryFile(t, seed, "other.txt", "transient version", "write transient version")
	transient := revParse(t, seed, "HEAD:other.txt")
	commitHistoryFile(t, seed, "other.txt", "latest version", "write latest version")
	runGit(t, seed, "push", "origin", "master")
	require.NoError(t, s.SyncMaster(ctx))
	tip := revParse(t, seed, "HEAD")
	require.Equal(t, tip, revParse(t, mirror, "HEAD"))
	assert.False(t, hasLocalGitObject(t, mirror, transient))
	assert.True(t, hasLocalGitObject(t, mirror, revParse(t, seed, "HEAD:other.txt")))

	// A cold lookup includes the root release and fetches both missing blobs.
	cold, err := s.ReleaseHistory(ctx, "prod", "svc", 4)
	require.NoError(t, err)
	require.Len(t, cold, 3)
	assert.Equal(t, []string{"current", "second", "first"}, []string{cold[0].Artifact.ID, cold[1].Artifact.ID, cold[2].Artifact.ID})
	assert.True(t, hasLocalGitObject(t, mirror, first))
	assert.True(t, hasLocalGitObject(t, mirror, second))
	assert.False(t, hasLocalGitObject(t, mirror, transient))
	assert.Equal(t, tip, revParse(t, mirror, "HEAD"))
	assert.Equal(t, tip, revParse(t, mirror, "FETCH_HEAD"))

	require.NoError(t, os.Rename(origin, origin+"-offline"))
	warm, err := s.ReleaseHistory(ctx, "prod", "svc", 4)
	require.NoError(t, err)
	assert.Equal(t, cold, warm)
}

func TestInitMasterRejectsUnfilteredRemote(t *testing.T) {
	seed, origin := newConfigOrigin(t)
	commitHistoryFile(t, seed, "some-file", "value", "initial")
	runGit(t, seed, "push", "origin", "master")
	runGit(t, origin, "config", "uploadpack.allowFilter", "false")
	s := &Service{Tracer: tracing.NewNoop(), ConfigRepoURL: origin}
	_, err := s.InitMasterRepo(context.Background())
	require.ErrorContains(t, err, "does not advertise Git object filtering")
	assert.Empty(t, s.MasterPath())
}

func newConfigOrigin(t *testing.T) (seed, origin string) {
	t.Helper()
	seed = newHistoryRepo(t)
	origin = filepath.Join(t.TempDir(), "origin")
	runGit(t, seed, "init", "--bare", "-b", "master", origin)
	runGit(t, origin, "config", "uploadpack.allowFilter", "true")
	runGit(t, seed, "remote", "add", "origin", origin)
	return seed, origin
}

func hasLocalGitObject(t *testing.T, dir, hash string) bool {
	t.Helper()
	repo, err := git.PlainOpen(dir)
	require.NoError(t, err)
	err = repo.Storer.HasEncodedObject(plumbing.NewHash(hash))
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		return false
	}
	require.NoError(t, err)
	return true
}
