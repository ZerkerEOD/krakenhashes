package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/require"
)

// TestHashTypeHandlers_JohnColumns drives the real create/update hash type
// handlers against the database. The key regression it guards: the admin edit
// dialog PUTs a body without the John keys, and that must not wipe the stored
// John columns.
func TestHashTypeHandlers_JohnColumns(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	repo := repository.NewHashTypeRepository(database)
	h := &hashlistHandler{hashTypeRepo: repo}

	r := mux.NewRouter()
	r.HandleFunc("/hashtypes", h.handleCreateHashType).Methods(http.MethodPost)
	r.HandleFunc("/hashtypes/{id}", h.handleUpdateHashType).Methods(http.MethodPut)

	// hash_types survives truncation; remove our rows explicitly.
	hashcatID := models.JohnOnlyHashTypeIDBase - 4242 // a free id in the hashcat range
	johnID := models.JohnOnlyHashTypeIDBase + 4242
	t.Cleanup(func() {
		_, _ = database.Exec(`DELETE FROM hash_types WHERE id IN ($1, $2)`, hashcatID, johnID)
	})

	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), "user_role", "admin"))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// Create without John keys: defaults.
	rec := do(http.MethodPost, "/hashtypes", `{"id":`+strconv.Itoa(hashcatID)+`,"name":"Hashcat test mode","is_enabled":false}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	ht, err := repo.GetByID(context.Background(), hashcatID)
	require.NoError(t, err)
	require.True(t, ht.HashcatSupported)
	require.Equal(t, models.JohnInputKindVerbatim, ht.JohnInputKind)
	require.Nil(t, ht.JohnFormat)

	// Set John formats explicitly.
	rec = do(http.MethodPut, "/hashtypes/"+strconv.Itoa(hashcatID),
		`{"id":`+strconv.Itoa(hashcatID)+`,"name":"Hashcat test mode","john_format":" nt ","john_opencl_format":"nt-opencl","john_input_kind":"pwdump"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp models.HashType
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotNil(t, resp.JohnFormat)
	require.Equal(t, "nt", *resp.JohnFormat, "trimmed")

	// Edit-dialog style update without John keys keeps them.
	rec = do(http.MethodPut, "/hashtypes/"+strconv.Itoa(hashcatID),
		`{"id":`+strconv.Itoa(hashcatID)+`,"name":"Renamed","description":"d","example":"e","is_enabled":true,"slow":false}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	ht, err = repo.GetByID(context.Background(), hashcatID)
	require.NoError(t, err)
	require.Equal(t, "Renamed", ht.Name)
	require.NotNil(t, ht.JohnFormat)
	require.Equal(t, "nt", *ht.JohnFormat)
	require.NotNil(t, ht.JohnOpenCLFormat)
	require.Equal(t, "nt-opencl", *ht.JohnOpenCLFormat)
	require.Equal(t, "pwdump", ht.JohnInputKind)
	require.True(t, ht.HashcatSupported)

	// Explicit null clears one column only.
	rec = do(http.MethodPut, "/hashtypes/"+strconv.Itoa(hashcatID),
		`{"name":"Renamed","john_opencl_format":null}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	ht, err = repo.GetByID(context.Background(), hashcatID)
	require.NoError(t, err)
	require.Nil(t, ht.JohnOpenCLFormat)
	require.NotNil(t, ht.JohnFormat)

	// Validation failures are 400 and change nothing.
	rec = do(http.MethodPut, "/hashtypes/"+strconv.Itoa(hashcatID), `{"name":"Renamed","hashcat_supported":false}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	rec = do(http.MethodPut, "/hashtypes/"+strconv.Itoa(hashcatID), `{"name":"Renamed","hashcat_supported":null}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	ht, err = repo.GetByID(context.Background(), hashcatID)
	require.NoError(t, err)
	require.True(t, ht.HashcatSupported)

	// John-only range: create must say hashcat_supported=false and name a format.
	rec = do(http.MethodPost, "/hashtypes", `{"id":`+strconv.Itoa(johnID)+`,"name":"John only","john_format":"fmt"}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	rec = do(http.MethodPost, "/hashtypes", `{"id":`+strconv.Itoa(johnID)+`,"name":"John only","hashcat_supported":false}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	rec = do(http.MethodPost, "/hashtypes", `{"id":`+strconv.Itoa(johnID)+`,"name":"John only","hashcat_supported":false,"john_format":"fmt"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	// Edit-dialog style update of the John-only row keeps hashcat_supported=false.
	rec = do(http.MethodPut, "/hashtypes/"+strconv.Itoa(johnID), `{"name":"John only v2","is_enabled":false}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	ht, err = repo.GetByID(context.Background(), johnID)
	require.NoError(t, err)
	require.False(t, ht.HashcatSupported)
	require.Equal(t, "fmt", *ht.JohnFormat)

	// Unknown id is still a 404.
	rec = do(http.MethodPut, "/hashtypes/"+strconv.Itoa(johnID+1), `{"name":"x"}`)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
}
