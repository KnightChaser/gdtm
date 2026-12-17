package platform

import (
	"os"
	"path/filepath"
)

const appDirName = "DriveTransferManager"

// AppDataDir returns the local application data directory (%LOCALAPPDATA%\DriveTransferManager).
func AppDataDir() (string, error) {
	if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
		return filepath.Join(localAppData, appDirName), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, appDirName), nil
}
