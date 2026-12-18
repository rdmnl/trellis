package payments

import "os"

func Touch(name string) {
	os.Chmod(name, 0o600) //nolint
	os.Chown(name, 0, 0)  //nolint:errcheck
	_ = len(name)         //nolint:govet // nothing to suppress here
	os.Lchown(name, 0, 0) //nolint:errcheck // best effort, the file may be gone
}
