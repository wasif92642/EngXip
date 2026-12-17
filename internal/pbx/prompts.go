package pbx

// Recorded audio an administrator uploads: menu prompts, hold music and
// voicemail greetings.

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"engxip/internal/media"
)

var promptRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (p *PBX) audioFile(dir, name string) (string, error) {
	if !promptRe.MatchString(name) {
		return "", errors.New("name may contain letters, digits, - and _")
	}
	return p.dataPath(dir, name+".wav"), nil
}

// SaveAudio stores a WAV file in dir ("prompts" or "greetings"), rejecting one
// that could not be played.
func (p *PBX) SaveAudio(dir, name string, wav []byte) error {
	path, err := p.audioFile(dir, name)
	if err != nil {
		return err
	}
	if err := mkdir(filepath.Dir(path)); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, wav, 0o600); err != nil {
		return err
	}
	defer os.Remove(tmp) // a no-op once renamed
	pcm, err := media.ReadWAV(tmp)
	if err != nil {
		return err
	}
	if len(pcm) == 0 {
		return errors.New("the recording is empty")
	}
	return os.Rename(tmp, path)
}

func (p *PBX) DeleteAudio(dir, name string) error {
	path, err := p.audioFile(dir, name)
	if err != nil {
		return err
	}
	return os.Remove(path)
}

// Prompts lists the uploaded prompt names.
func (p *PBX) Prompts() []string {
	out := []string{}
	files, _ := filepath.Glob(p.dataPath("prompts", "*.wav"))
	for _, f := range files {
		out = append(out, strings.TrimSuffix(filepath.Base(f), ".wav"))
	}
	slices.Sort(out)
	return out
}
