//go:build r01

package main

import "testing"

func TestR01ConfirmedProgress(t *testing.T) { exerciseUpload(t, false, 0, true, false) }
func TestR01SinglePUT(t *testing.T)         { exerciseUpload(t, false, 0, false, true) }
