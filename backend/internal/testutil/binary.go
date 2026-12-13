package testutil

import (
	"context"
	"fmt"
	"io"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary"
)

// FakeBinaryManager is an in-memory binary.Manager for resolution tests. It
// holds Versions in the order ListVersions returns them (the real store
// orders by created_at DESC). ListVersions honours the "binary_type" and
// "is_active" filters the real store applies in SQL, unless IgnoreTypeFilter
// is set, which models a buggy store that returns every type so tests can
// prove the callers filter by type themselves.
//
// Only the read paths used by resolution are implemented; the rest return an
// error so an unexpected call fails the test loudly.
type FakeBinaryManager struct {
	Versions         []*binary.BinaryVersion
	IgnoreTypeFilter bool
}

var _ binary.Manager = (*FakeBinaryManager)(nil)

// NewFakeBinaryVersion builds an active, verified binary row.
func NewFakeBinaryVersion(id int64, t binary.BinaryType, version string, isDefault bool) *binary.BinaryVersion {
	v := version
	return &binary.BinaryVersion{
		ID:                 id,
		BinaryType:         t,
		CompressionType:    binary.CompressionType7z,
		FileName:           fmt.Sprintf("%s-%s.7z", t, version),
		IsActive:           true,
		IsDefault:          isDefault,
		VerificationStatus: binary.VerificationStatusVerified,
		Version:            &v,
	}
}

func (f *FakeBinaryManager) ListVersions(ctx context.Context, filters map[string]interface{}) ([]*binary.BinaryVersion, error) {
	var out []*binary.BinaryVersion
	for _, v := range f.Versions {
		if want, ok := filters["binary_type"]; ok && !f.IgnoreTypeFilter {
			if fmt.Sprint(want) != string(v.BinaryType) {
				continue
			}
		}
		if want, ok := filters["is_active"]; ok {
			if b, isBool := want.(bool); isBool && b != v.IsActive {
				continue
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// GetDefault mirrors the store: the active default of that type, or an error.
func (f *FakeBinaryManager) GetDefault(ctx context.Context, t binary.BinaryType) (*binary.BinaryVersion, error) {
	for _, v := range f.Versions {
		if v.BinaryType == t && v.IsDefault && v.IsActive {
			return v, nil
		}
	}
	return nil, fmt.Errorf("no default binary version found for type: %s", t)
}

func (f *FakeBinaryManager) GetVersion(ctx context.Context, id int64) (*binary.BinaryVersion, error) {
	for _, v := range f.Versions {
		if v.ID == id {
			return v, nil
		}
	}
	return nil, fmt.Errorf("binary version not found: %d", id)
}

var errFakeBinaryManager = fmt.Errorf("FakeBinaryManager: method not implemented")

func (f *FakeBinaryManager) AddVersion(ctx context.Context, v *binary.BinaryVersion) error {
	return errFakeBinaryManager
}
func (f *FakeBinaryManager) VerifyVersion(ctx context.Context, id int64) error {
	return errFakeBinaryManager
}
func (f *FakeBinaryManager) DownloadBinary(ctx context.Context, v *binary.BinaryVersion) error {
	return errFakeBinaryManager
}
func (f *FakeBinaryManager) DeleteVersion(ctx context.Context, id int64) error {
	return errFakeBinaryManager
}
func (f *FakeBinaryManager) SetDefaultVersion(ctx context.Context, id int64) error {
	return errFakeBinaryManager
}
func (f *FakeBinaryManager) GetLatestActive(ctx context.Context, t binary.BinaryType) (*binary.BinaryVersion, error) {
	return nil, errFakeBinaryManager
}

// CountActiveBinaries counts active, verified versions of a type, mirroring the
// real store (is_active AND verification_status = verified).
func (f *FakeBinaryManager) CountActiveBinaries(ctx context.Context, t binary.BinaryType) (int, error) {
	count := 0
	for _, v := range f.Versions {
		if v.BinaryType == t && v.IsActive && v.VerificationStatus == binary.VerificationStatusVerified {
			count++
		}
	}
	return count, nil
}
func (f *FakeBinaryManager) ExtractBinary(ctx context.Context, id int64) error {
	return errFakeBinaryManager
}
func (f *FakeBinaryManager) GetLocalBinaryPath(ctx context.Context, id int64) (string, error) {
	return "", errFakeBinaryManager
}
func (f *FakeBinaryManager) AddVersionFromUpload(ctx context.Context, v *binary.BinaryVersion, file io.Reader, fileSize int64) error {
	return errFakeBinaryManager
}
