//go:build !linux

package importer

// workdir has no implementation off Linux: platformCheck refuses first, and
// every other primitive answers ErrNotLinux in case anything reaches it.
type workdir struct{}

func platformCheck() error { return ErrNotLinux }

func checkWritable(string) error { return ErrNotLinux }

func openWorkdir(string) (*workdir, error) { return nil, ErrNotLinux }

func (*workdir) close() {}

func (*workdir) lock() error { return ErrNotLinux }

func (*workdir) makeImport() error { return ErrNotLinux }

func (*workdir) publish(func() error, func(string) error) ([]string, bool, error) {
	return nil, false, ErrNotLinux
}
