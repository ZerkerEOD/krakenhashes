package routes

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// hashTypeJohnKeys records which John-related keys a hash type request body
// contained. Absent keys must be told apart from explicit null/false/"" so that
// an update which omits them (the admin edit dialog does) keeps the stored
// values instead of resetting them.
type hashTypeJohnKeys struct {
	JohnFormat       bool
	JohnOpenCLFormat bool
	HashcatSupported bool
	JohnInputKind    bool
	JohnMinVersion   bool
}

// errHashcatSupportedNull is returned when hashcat_supported is sent as null.
// The column is NOT NULL, so null has no meaning.
var errHashcatSupportedNull = errors.New("hashcat_supported must be true or false, not null")

// decodeHashTypeRequest decodes a hash type request body into a HashType and
// reports which John-related keys were present. Key matching is
// case-insensitive, like encoding/json's own struct field matching, so presence
// agrees with what was actually decoded into the struct.
func decodeHashTypeRequest(body []byte) (models.HashType, hashTypeJohnKeys, error) {
	var hashType models.HashType
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&hashType); err != nil {
		return models.HashType{}, hashTypeJohnKeys{}, err
	}

	var raw map[string]json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&raw); err != nil {
		return models.HashType{}, hashTypeJohnKeys{}, err
	}

	var keys hashTypeJohnKeys
	for k, v := range raw {
		switch {
		case strings.EqualFold(k, "john_format"):
			keys.JohnFormat = true
		case strings.EqualFold(k, "john_opencl_format"):
			keys.JohnOpenCLFormat = true
		case strings.EqualFold(k, "hashcat_supported"):
			if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				return models.HashType{}, hashTypeJohnKeys{}, errHashcatSupportedNull
			}
			keys.HashcatSupported = true
		case strings.EqualFold(k, "john_input_kind"):
			keys.JohnInputKind = true
		case strings.EqualFold(k, "john_min_version"):
			keys.JohnMinVersion = true
		}
	}
	return hashType, keys, nil
}

// applyHashTypeJohnDefaults fills the John-related fields the request omitted.
// On create (stored == nil) an absent hashcat_supported means true and an
// absent john_input_kind means verbatim; absent formats stay NULL. On update the
// stored row's values are kept for every absent key. Explicitly sent values,
// including null and false, are left as decoded.
func applyHashTypeJohnDefaults(hashType *models.HashType, keys hashTypeJohnKeys, stored *models.HashType) {
	if stored == nil {
		if !keys.HashcatSupported {
			hashType.HashcatSupported = true
		}
		if !keys.JohnInputKind {
			hashType.JohnInputKind = models.JohnInputKindVerbatim
		}
		return
	}

	if !keys.JohnFormat {
		hashType.JohnFormat = stored.JohnFormat
	}
	if !keys.JohnOpenCLFormat {
		hashType.JohnOpenCLFormat = stored.JohnOpenCLFormat
	}
	if !keys.HashcatSupported {
		hashType.HashcatSupported = stored.HashcatSupported
	}
	if !keys.JohnInputKind {
		hashType.JohnInputKind = stored.JohnInputKind
	}
	if !keys.JohnMinVersion {
		hashType.JohnMinVersion = stored.JohnMinVersion
	}
}

// prepareHashTypeJohnFields applies defaults, normalizes and validates the
// John-related fields of a create (stored == nil) or update request.
func prepareHashTypeJohnFields(hashType *models.HashType, keys hashTypeJohnKeys, stored *models.HashType) error {
	applyHashTypeJohnDefaults(hashType, keys, stored)
	hashType.NormalizeJohnFields()
	return hashType.ValidateJohnFields()
}
