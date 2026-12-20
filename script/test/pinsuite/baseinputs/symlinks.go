package baseinputs

import "path/filepath"

func filepathEvalSymlinks(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
