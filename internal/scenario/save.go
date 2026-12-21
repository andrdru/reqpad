package scenario

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SaveVars atomically updates value tokens of changed top-level vars, preserving untouched lines and comments.
// It returns ErrVarsModified without writing if any changed line was modified manually since the scenario was loaded.
func SaveVars(sc *Scenario, changed map[string]string) error {
	if sc == nil {
		return fmt.Errorf("scenario.SaveVars: %w", ErrNoPath)
	}

	if len(changed) == 0 {
		return nil
	}

	if sc.Path == "" {
		return fmt.Errorf("scenario.SaveVars: %w", ErrNoPath)
	}

	writePath, err := resolveWritePath(sc.Path)
	if err != nil {
		return fmt.Errorf("scenario.SaveVars: %w", err)
	}

	info, err := os.Stat(writePath)
	if err != nil {
		return fmt.Errorf("scenario.SaveVars: %w", err)
	}

	data, err := os.ReadFile(sc.Path)
	if err != nil {
		return fmt.Errorf("scenario.SaveVars: %w", err)
	}

	fresh, err := Parse(string(data), sc.Path)
	if err != nil {
		return fmt.Errorf("scenario.SaveVars: %w: %w", ErrVarsModified, err)
	}

	names := make([]string, 0, len(changed))
	for name := range changed {
		names = append(names, name)
	}

	sort.Strings(names)

	lines := strings.Split(string(data), "\n")
	modified := false

	for _, name := range names {
		snap, ok := sc.Var(name)
		if !ok {
			return fmt.Errorf("scenario.SaveVars: %w: %s", ErrUnknownVar, name)
		}

		current, ok := fresh.Var(name)
		if !ok {
			return fmt.Errorf("scenario.SaveVars: %w: %s", ErrVarsModified, name)
		}

		if current.LineIndex != snap.LineIndex || current.ValueRaw != snap.ValueRaw {
			return fmt.Errorf("scenario.SaveVars: %w: %s", ErrVarsModified, name)
		}

		formatted := formatValueForType(changed[name], snap.Type)
		if formatted == current.ValueRaw {
			continue
		}

		lines[current.LineIndex] = current.Prefix + formatted + current.Suffix
		modified = true
	}

	if !modified {
		return nil
	}

	updated := strings.Join(lines, "\n")

	reparsed, err := Parse(updated, sc.Path)
	if err != nil {
		return fmt.Errorf("scenario.SaveVars: %w", err)
	}

	if err := writeAtomic(writePath, []byte(updated), info.Mode().Perm()); err != nil {
		return fmt.Errorf("scenario.SaveVars: %w", err)
	}

	sc.Vars = reparsed.Vars
	sc.VarSeparators = reparsed.VarSeparators
	sc.VarSeparatorLabels = reparsed.VarSeparatorLabels

	return nil
}

func resolveWritePath(path string) (string, error) {
	lf, err := os.Lstat(path)
	if err != nil {
		return "", err
	}

	if lf.Mode()&os.ModeSymlink == 0 {
		return path, nil
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}

	return resolved, nil
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)

	tmp, err := os.CreateTemp(dir, ".reqpad-*.tmp")
	if err != nil {
		return fmt.Errorf("scenario.writeAtomic: %w", err)
	}

	tmpName := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("scenario.writeAtomic: %w", closeAndRemove(tmp, tmpName, err))
	}

	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("scenario.writeAtomic: %w", closeAndRemove(tmp, tmpName, err))
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("scenario.writeAtomic: %w", removeJoined(tmpName, err))
	}

	if err := os.Chmod(tmpName, perm); err != nil {
		return fmt.Errorf("scenario.writeAtomic: %w", removeJoined(tmpName, err))
	}

	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("scenario.writeAtomic: %w", removeJoined(tmpName, err))
	}

	return nil
}

func closeAndRemove(f *os.File, name string, cause error) error {
	err := cause
	if cerr := f.Close(); cerr != nil {
		err = errors.Join(err, cerr)
	}

	return removeJoined(name, err)
}

func removeJoined(name string, cause error) error {
	if rerr := os.Remove(name); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return errors.Join(cause, rerr)
	}

	return cause
}
