package git

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"

	"github.com/pkg/errors"
)

func (s *Service) configGitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // Git receives individual arguments, not shell input.
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
	if s.SSHPrivateKeyPath != "" {
		// Git runs GIT_SSH_COMMAND through a shell. Quote the identity path;
		// leave host key verification to the existing SSH configuration.
		identity := "'" + strings.ReplaceAll(s.SSHPrivateKeyPath, "'", "'\"'\"'") + "'"
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes -o IdentitiesOnly=yes -i "+identity)
	}
	return cmd
}

func (s *Service) runConfigGit(ctx context.Context, dir string, args ...string) error {
	cmd := s.configGitCommand(ctx, dir, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.Wrapf(err, "git %s: %s", args[0], strings.TrimSpace(stderr.String()))
	}
	if strings.Contains(stderr.String(), "filtering not recognized by server") {
		return errors.New("config repository remote does not support Git object filtering")
	}
	return nil
}

// Check protocol v2 capabilities before cloning: Git otherwise warns and
// silently downloads historical blobs when an origin doesn't support filters.
func (s *Service) checkBlobFiltering(ctx context.Context, dir string) error {
	cmd := s.configGitCommand(ctx, dir, "-c", "protocol.version=2", "ls-remote", "--heads", "--", s.ConfigRepoURL, "refs/heads/master")
	cmd.Env = append(cmd.Env, "GIT_TRACE_PACKET=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.Wrapf(err, "inspect Git remote capabilities: %s", strings.TrimSpace(stderr.String()))
	}
	for _, line := range strings.Split(stderr.String(), "\n") {
		_, capabilities, ok := strings.Cut(line, "ls-remote< fetch=")
		if ok {
			for _, capability := range strings.Fields(capabilities) {
				if capability == "filter" {
					return nil
				}
			}
		}
	}
	return errors.New("config repository remote does not advertise Git object filtering (protocol v2)")
}

func (s *Service) cloneMaster(ctx context.Context, dir string) error {
	if err := s.checkBlobFiltering(ctx, dir); err != nil {
		return err
	}
	return s.runConfigGit(ctx, dir, "clone", "--no-local", "--single-branch", "--branch", "master", "--no-tags",
		"--filter=blob:none", "--", s.ConfigRepoURL, ".")
}

// Fetch only the requested blobs in one round trip. Pass object IDs on
// stdin to avoid argument limits, and leave FETCH_HEAD alone so this can
// run alongside a branch fetch in SyncMaster.
func (s *Service) fetchConfigBlobs(ctx context.Context, ids []string) error {
	cmd := s.configGitCommand(ctx, s.MasterPath(), "-c", "fetch.negotiationAlgorithm=noop", "fetch", "--no-tags",
		"--no-write-fetch-head", "--no-auto-maintenance", "--no-recurse-submodules", "--filter=blob:none", "--stdin", "origin")
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.Wrapf(err, "fetch release artifact blobs: %s", strings.TrimSpace(string(out)))
}
