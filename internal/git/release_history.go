package git

import (
	"context"
	"io"
	"path"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/lunarway/release-manager/internal/artifact"
	"github.com/lunarway/release-manager/internal/commitinfo"
	"github.com/pkg/errors"
)

type HistoricalRelease struct {
	Info       commitinfo.CommitInfo
	Namespace  string
	ReleasedAt time.Time
	Artifact   artifact.Spec
}

type releaseMatch struct {
	HistoricalRelease
	commit plumbing.Hash
	blob   plumbing.Hash
}

// ReleaseHistory finds artifact file changes on a fixed snapshot of master.
// Traversing commits and trees does not fetch historical blobs; only the
// selected artifact files are materialized, without a checkout.
func (s *Service) ReleaseHistory(ctx context.Context, environment, service string, count int) ([]HistoricalRelease, error) {
	span, ctx := s.Tracer.FromCtx(ctx, "git.ReleaseHistory")
	defer span.End()
	if count <= 0 {
		return nil, nil
	}

	repo, err := git.PlainOpen(s.MasterPath())
	if err != nil {
		return nil, errors.Wrap(err, "open config history")
	}
	matches, err := locateArtifactHistory(ctx, repo, environment, service, s.ArtifactFileName, count)
	if err != nil {
		return nil, errors.Wrap(err, "locate release artifacts")
	}
	repo, err = s.fetchMissingReleaseArtifacts(ctx, repo, matches)
	if err != nil {
		return nil, err
	}
	return readReleaseArtifacts(ctx, repo, matches)
}

func (s *Service) fetchMissingReleaseArtifacts(ctx context.Context, repo *git.Repository, matches []releaseMatch) (*git.Repository, error) {
	var missing []string
	checked := make(map[plumbing.Hash]bool)
	for _, match := range matches {
		if checked[match.blob] {
			continue
		}
		checked[match.blob] = true
		switch err := repo.Storer.HasEncodedObject(match.blob); {
		case err == nil:
		case errors.Is(err, plumbing.ErrObjectNotFound):
			missing = append(missing, match.blob.String())
		default:
			return nil, errors.Wrap(err, "check for release artifact blob")
		}
	}
	if len(missing) == 0 {
		return repo, nil
	}
	if err := s.fetchConfigBlobs(ctx, missing); err != nil {
		return nil, err
	}

	// Reopen to see the new pack indexes.
	repo, err := git.PlainOpen(s.MasterPath())
	return repo, errors.Wrap(err, "reopen config history")
}

func readReleaseArtifacts(ctx context.Context, repo *git.Repository, matches []releaseMatch) ([]HistoricalRelease, error) {
	var releases []HistoricalRelease
	for _, match := range matches {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		spec, err := readArtifactBlob(repo, match.blob)
		if err != nil {
			return nil, errors.Wrapf(err, "read release artifact at %s", match.commit)
		}
		match.Artifact = spec
		releases = append(releases, match.HistoricalRelease)
	}
	return releases, nil
}

func locateArtifactHistory(ctx context.Context, repo *git.Repository, environment, service, filename string, count int) ([]releaseMatch, error) {
	tip, err := repo.Reference(plumbing.Master, true)
	if err != nil {
		return nil, errors.Wrap(err, "resolve config repository master")
	}
	commits, err := repo.Log(&git.LogOptions{From: tip.Hash()})
	if err != nil {
		return nil, err
	}
	defer commits.Close()

	var matches []releaseMatch
	for len(matches) < count {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		commit, err := commits.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}

		// Most commits are for an unrelated service. Only examine tree
		// metadata for commits whose messages identify the requested release.
		info, err := commitinfo.ParseCommitInfo(commit.Message)
		if err != nil || !strings.EqualFold(info.Environment, environment) || !strings.EqualFold(info.Service, service) {
			continue
		}
		ns, blob, err := changedArtifact(commit, environment, service, filename)
		if err != nil {
			return nil, errors.Wrapf(err, "inspect release paths at %s", commit.Hash)
		}
		if blob != plumbing.ZeroHash {
			matches = append(matches, releaseMatch{
				HistoricalRelease: HistoricalRelease{Info: info, Namespace: ns, ReleasedAt: commit.Committer.When},
				commit:            commit.Hash,
				blob:              blob,
			})
		}
	}
	return matches, nil
}

// changedArtifact checks only the requested service's artifact file in each
// namespace. Only actual root commits are compared against an empty tree.
func changedArtifact(commit *object.Commit, environment, service, filename string) (string, plumbing.Hash, error) {
	tree, err := commit.Tree()
	if err != nil {
		return "", plumbing.ZeroHash, err
	}
	releaseDir := path.Join(environment, "releases")
	releases, err := tree.Tree(releaseDir)
	if errors.Is(err, object.ErrDirectoryNotFound) {
		return "", plumbing.ZeroHash, nil
	}
	if err != nil {
		return "", plumbing.ZeroHash, err
	}

	var previous *object.Tree
	if commit.NumParents() > 0 {
		parent, err := commit.Parent(0)
		if err != nil {
			return "", plumbing.ZeroHash, err
		}
		previous, err = parent.Tree()
		if err != nil {
			return "", plumbing.ZeroHash, err
		}
	}
	for _, namespace := range releases.Entries {
		if namespace.Mode != filemode.Dir {
			continue
		}
		rel := path.Join(namespace.Name, service, filename)
		entry, err := releases.FindEntry(rel)
		if errors.Is(err, object.ErrEntryNotFound) || errors.Is(err, object.ErrDirectoryNotFound) {
			continue
		}
		if err != nil {
			return "", plumbing.ZeroHash, err
		}
		if !entry.Mode.IsFile() || entry.Mode == filemode.Symlink {
			continue
		}
		if previous != nil {
			old, err := previous.FindEntry(path.Join(releaseDir, rel))
			if err != nil && !errors.Is(err, object.ErrEntryNotFound) && !errors.Is(err, object.ErrDirectoryNotFound) {
				return "", plumbing.ZeroHash, err
			}
			if old != nil && old.Hash == entry.Hash && old.Mode == entry.Mode {
				continue
			}
		}
		return namespace.Name, entry.Hash, nil
	}
	return "", plumbing.ZeroHash, nil
}

func readArtifactBlob(repo *git.Repository, hash plumbing.Hash) (artifact.Spec, error) {
	blob, err := object.GetBlob(repo.Storer, hash)
	if err != nil {
		return artifact.Spec{}, err
	}
	r, err := blob.Reader()
	if err != nil {
		return artifact.Spec{}, err
	}
	defer r.Close()
	return artifact.Decode(r)
}
