//go:build !linux && !windows

package timesync

import "errors"

func clockProblems() ([]string, []any, error) {
	return nil, nil, errors.ErrUnsupported
}
