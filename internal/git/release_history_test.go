package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lunarway/release-manager/internal/commitinfo"
	"github.com/lunarway/release-manager/internal/intent"
	"github.com/lunarway/release-manager/internal/tracing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReleaseHistory(t *testing.T) {
	dir := newHistoryRepo(t)
	const opsArtifact = "prod/releases/ops/svc/artifact.json"
	commitHistoryFile(t, dir, "prod/releases/aaa/svc/artifact.json", `{"id":"unchanged"}`, "initial config")
	commitHistoryFile(t, dir, opsArtifact, `{"id":"first"}`, "[prod/svc] release first by test@example.com")
	releaser := commitinfo.NewPersonInfo("Test", "test@example.com")
	commitHistoryFile(t, dir, opsArtifact, `{"id":"second"}`,
		commitinfo.ReleaseCommitMessage("prod", "svc", "second", intent.NewReleaseArtifact(), releaser, releaser))
	commitHistoryFile(t, dir, opsArtifact, `{"id":"manual"}`, "manually edit an artifact")
	commitHistoryFile(t, dir, "unrelated.txt", "unrelated", "[prod/svc] release unrelated by test@example.com")
	commitHistoryFile(t, dir, "prod/releases/prod/svc/artifact.json", `{"id":"current"}`, "[prod/svc] release current by test@example.com")

	// Read from master even when HEAD points elsewhere. The lookup must not
	// move HEAD or modify the checked-out files.
	runGit(t, dir, "checkout", "--detach", "master~1")
	head := revParse(t, dir, "HEAD")
	s := &Service{Tracer: tracing.NewNoop(), ArtifactFileName: "artifact.json", masterPath: dir}
	history, err := s.ReleaseHistory(context.Background(), "prod", "svc", 4)
	require.NoError(t, err)
	require.Len(t, history, 3)
	assert.Equal(t, "current", history[0].Artifact.ID)
	assert.Equal(t, "prod", history[0].Namespace)
	assert.Equal(t, "second", history[1].Artifact.ID)
	assert.Equal(t, "ops", history[1].Namespace)
	assert.Equal(t, "test@example.com", history[1].Info.ReleasedBy.Email)
	assert.Equal(t, "first", history[2].Artifact.ID)
	assert.Equal(t, head, revParse(t, dir, "HEAD"))
	contents, err := os.ReadFile(filepath.Join(dir, opsArtifact))
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"manual"}`, string(contents))
}

func TestReleaseHistoryPreservesMergeOrder(t *testing.T) {
	dir := newHistoryRepo(t)
	commitHistoryFile(t, dir, "prod/releases/base/svc/artifact.json", `{"id":"base"}`, "[prod/svc] release base by test@example.com")
	runGit(t, dir, "checkout", "-b", "topic")
	commitHistoryFile(t, dir, "prod/releases/topic/svc/artifact.json", `{"id":"topic"}`, "[prod/svc] release topic by test@example.com")
	runGit(t, dir, "checkout", "master")
	commitHistoryFile(t, dir, "prod/releases/prod/svc/artifact.json", `{"id":"master"}`, "[prod/svc] release master by test@example.com")
	runGit(t, dir, "merge", "--no-ff", "--no-edit", "topic")

	s := &Service{Tracer: tracing.NewNoop(), ArtifactFileName: "artifact.json", masterPath: dir}
	history, err := s.ReleaseHistory(context.Background(), "prod", "svc", 3)
	require.NoError(t, err)
	require.Len(t, history, 3)
	assert.Equal(t, []string{"master", "base", "topic"}, []string{history[0].Artifact.ID, history[1].Artifact.ID, history[2].Artifact.ID})
}

func newHistoryRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "master")
	configureIdentity(t, dir)
	return dir
}

func commitHistoryFile(t *testing.T, dir, path, content, message string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0o755))
	writeFile(t, dir, path, content)
	runGit(t, dir, "add", path)
	runGit(t, dir, "commit", "-m", message)
}
