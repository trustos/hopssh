//go:build !darwin || ios

package scdns

type noStore struct{}

func systemStore() store { return noStore{} }

func (noStore) has() (bool, error) { return false, ErrUnsupported }
func (noStore) put(Entry) error    { return ErrUnsupported }
func (noStore) drop(string) error  { return ErrUnsupported }
