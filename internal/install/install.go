package install

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const DefaultBaseDir = "/opt/VLX_PathFlow"

// Run executes the interactive root-only installer deploying VLX_PathFlow into /opt/VLX_PathFlow.
func Run() {
	fmt.Println("Running VLX_PathFlow installer...")

	// 1. Root Check (no sudo — run directly as root)
	if os.Geteuid() != 0 {
		log.Fatal("Error: 'install' must be run as root.")
	}

	// 2. Directory Creation
	baseDir := DefaultBaseDir
	binDir := filepath.Join(baseDir, "bin")
	etcDir := filepath.Join(baseDir, "etc")
	varDir := filepath.Join(baseDir, "var")
	staticDir := filepath.Join(baseDir, "static")

	for _, dir := range []string{baseDir, binDir, staticDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			log.Fatalf("Failed to create directory %s: %v", dir, err)
		}
	}
	for _, dir := range []string{etcDir, varDir} {
		if err := os.MkdirAll(dir, 0750); err != nil {
			log.Fatalf("Failed to create directory %s: %v", dir, err)
		}
		_ = os.Chmod(dir, 0750)
	}
	fmt.Println("Created installation directories in", baseDir)

	// 3. Binary Copying
	exePath, err := os.Executable()
	if err != nil {
		log.Fatalf("Failed to resolve executable path: %v", err)
	}
	exeDir := filepath.Dir(exePath)

	destExePath := filepath.Join(binDir, "VLX_PathFlow")
	if err := copyFile(exePath, destExePath, 0755); err != nil {
		log.Fatalf("Failed to copy executable to %s: %v", destExePath, err)
	}
	fmt.Println("Copied executable to", destExePath)

	frontendInstalled := false
	frontendExePath := filepath.Join(exeDir, "VLX_PathFlow_frontend")
	if _, err := os.Stat(frontendExePath); err == nil {
		destFrontendPath := filepath.Join(binDir, "VLX_PathFlow_frontend")
		if err := copyFile(frontendExePath, destFrontendPath, 0755); err != nil {
			log.Printf("Warning: Failed to copy frontend executable to %s: %v", destFrontendPath, err)
		} else {
			fmt.Println("Copied frontend executable to", destFrontendPath)
			frontendInstalled = true
		}
	} else {
		log.Printf("Warning: Frontend executable not found at %s. Skipping frontend install.", frontendExePath)
	}

	// 4. Static Overlay Assets & Configuration Merging
	installStaticAssets(filepath.Dir(exeDir), exeDir, staticDir)
	handleConfigurationFiles(findConfigDir(filepath.Dir(exeDir), exeDir), etcDir)

	// 5. User Prompt & Management
	chosenUser := promptAndManageUser()

	// 6. Finalize Settings, Database, Ownership & Systemd Units
	finalizeInstallation(etcDir, baseDir, chosenUser, frontendInstalled)
}

func findConfigDir(parentDir, exeDir string) string {
	for _, c := range []string{
		filepath.Join(exeDir, "config"),
		filepath.Join(parentDir, "config"),
		"config",
	} {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			return c
		}
	}
	return "config"
}

// copyFile atomically copies src to dst using a temporary file in dst's directory
// followed by os.Rename. This prevents ETXTBSY ("text file busy") errors when upgrading
// a running VLX_PathFlow binary on Linux and avoids partial writes.
func copyFile(src, dst string, mode os.FileMode) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	if dstInfo, err := os.Stat(dst); err == nil && os.SameFile(srcInfo, dstInfo) {
		return nil
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(filepath.Dir(dst), ".vlx-install-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func installStaticAssets(parentDir, exeDir, destStaticDir string) {
	candidates := []string{
		filepath.Join(exeDir, "static"),
		filepath.Join(parentDir, "static"),
		"static",
	}
	var srcStatic string
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			srcStatic = c
			break
		}
	}
	if srcStatic == "" {
		log.Println("Warning: static/ directory not found near installer binary; skipping static overlay copy.")
		return
	}

	entries, err := os.ReadDir(srcStatic)
	if err != nil {
		log.Printf("Warning: Failed to read static directory %s: %v", srcStatic, err)
		return
	}
	copied := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".html" && ext != ".js" && ext != ".css" {
			continue // Never copy Go source files (e.g. embed.go) into runtime static/
		}
		srcFile := filepath.Join(srcStatic, entry.Name())
		dstFile := filepath.Join(destStaticDir, entry.Name())
		if err := copyFile(srcFile, dstFile, 0644); err != nil {
			log.Printf("Warning: Failed to copy static asset %s: %v", entry.Name(), err)
			continue
		}
		copied++
	}
	fmt.Printf("Installed %d static overlay asset(s) to %s\n", copied, destStaticDir)
}
