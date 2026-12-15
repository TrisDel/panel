package upgrade

import "os/exec"

// runTar builds a gzipped tarball with the system tar, so the tests
// exercise what a real release contains.
func runTar(out, dir, name string) error {
	return exec.Command("tar", "-czf", out, "-C", dir, name).Run()
}

// runTarTransform builds one whose entries are renamed, for the path
// traversal test.
func runTarTransform(out, dir, name, as string) error {
	return exec.Command("tar", "-czf", out, "-C", dir,
		"--transform", "s|^"+name+"|"+as+"|", name).Run()
}
