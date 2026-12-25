package agentconfig

import (
	"errors"
	"os"
	"path"

	"github.com/itbm-labs/sandpit/internal/agents"
)

// Skills of the store of Sandpit (package skills). They come in the same copy
// as the configuration of the user, so the sandbox sees them read-only and
// gets a link to each one.

// SkipName tells if a file or a folder of a skill is of no use for an agent,
// for example ".git".
func SkipName(name string) bool { return skipName(name) }

// SecretName tells if a file name is the usual name of a file with a login or
// a key.
func SecretName(name string) bool { return secretName(name) }

// ErrTaken means that the copy has an item with the name of the skill.
var ErrTaken = errors.New("your configuration of the agent has an item with this name")

// AddSkill copies the skill in the folder src to the copy dst under the name
// name, in the skills folder d. It makes dst when it does not exist. It
// returns the links for the sandbox, as Result.Links.
func AddSkill(dst string, d agents.UserFolder, name, src string) ([]string, error) {
	rel := path.Join(d.Path, name)
	if _, err := os.Lstat(join(dst, rel)); err == nil {
		return nil, ErrTaken
	}
	if _, err := os.Lstat(dst); errors.Is(err, os.ErrNotExist) {
		if err := makeDir(dst); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(src)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s := &stage{dst: dst}
	if err := s.copyDir(root, ".", rel, join(dst, rel), d, 0); err != nil {
		return nil, errors.Join(err, os.RemoveAll(join(dst, rel)))
	}
	if !d.NoDirLinks {
		return []string{rel}, nil
	}
	list, err := os.ReadDir(join(dst, rel))
	if err != nil {
		return nil, err
	}
	links := make([]string, 0, len(list))
	for _, de := range list {
		links = append(links, path.Join(rel, de.Name()))
	}
	return links, nil
}
