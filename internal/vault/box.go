package vault

import "errors"

// SealLocked and OpenLocked protect a value that is kept outside the
// credentials table with the locked group's key, so they need an open vault.
// label ties the value to its place: with another label it doesn't open.
func (v *Vault) SealLocked(plain []byte, label string) ([]byte, error) {
	k, err := v.key(Locked)
	if err != nil {
		return nil, err
	}
	defer clear(k)
	return seal(k, plain, "locked|"+label)
}

func (v *Vault) OpenLocked(sealed []byte, label string) ([]byte, error) {
	k, err := v.key(Locked)
	if err != nil {
		return nil, err
	}
	defer clear(k)
	p, err := open(k, sealed, "locked|"+label)
	if err != nil {
		return nil, errors.New("the stored credential doesn't fit this entry any more: enter it again")
	}
	return p, nil
}
