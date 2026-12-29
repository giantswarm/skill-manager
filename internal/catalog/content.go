package catalog

import (
	"context"
	"fmt"
	"io/fs"
	"strings"

	"github.com/giantswarm/skill-manager/internal/skills"
)

// Skill reads the skill at dir of repoURL at commit: its SKILL.md split into
// frontmatter and instructions, and its file list.
func (s *Service) Skill(ctx context.Context, repoURL, commit, dir string) (*skills.SkillContent, error) {
	reader, commit, dir, err := s.allowContent(ctx, repoURL, commit, dir)
	if err != nil {
		return nil, err
	}
	c, err := reader.Skill(ctx, repoURL, commit, dir)
	if err != nil {
		return nil, classify(err)
	}
	return c, nil
}

// SkillFile reads one file of the skill at dir; file is relative to dir.
func (s *Service) SkillFile(ctx context.Context, repoURL, commit, dir, file string) (*skills.FileContent, error) {
	reader, commit, dir, err := s.allowContent(ctx, repoURL, commit, dir)
	if err != nil {
		return nil, err
	}
	if file == "." || !fs.ValidPath(file) {
		return nil, fmt.Errorf("%w: file %q must be a path relative to the skill directory", ErrInvalid, file)
	}
	f, err := reader.SkillFile(ctx, repoURL, commit, dir, file)
	if err != nil {
		return nil, classify(err)
	}
	return f, nil
}

// allowContent refuses a content read the catalogue does not list: not at a
// full commit, outside every configured source, or from a private repository
// the user cannot read. It returns what reads the skill for the user, the
// commit in lower case and dir cleaned.
func (s *Service) allowContent(ctx context.Context, repoURL, commit, dir string) (ContentReader, string, string, error) {
	if !skills.CommitPattern.MatchString(commit) {
		return nil, "", "", fmt.Errorf("%w: commit %q must be a full commit id", ErrInvalid, commit)
	}
	dir, err := skills.CleanPath(dir)
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	var outside error
	if !s.skills.Holds(repoURL, dir) {
		outside = fmt.Errorf("%w: %s at %q is in no configured skill source", ErrInvalid, repoURL, dir)
		if !s.hidesUnknown(repoURL) {
			return nil, "", "", outside
		}
	}
	access, err := s.open(ctx, repoURL, s.callGrants())
	if err != nil {
		return nil, "", "", classify(err)
	}
	if outside != nil {
		// Said only of a project the user can read: that another one is
		// configured would tell that it exists.
		return nil, "", "", outside
	}
	if access != nil {
		return access, strings.ToLower(commit), dir, nil
	}
	return s.skills, strings.ToLower(commit), dir, nil
}
