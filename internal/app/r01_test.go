//go:build r01

package app

import "testing"

func TestR01SinglePUT(t *testing.T) { exerciseUpload(t, false, 0, false, true) }
