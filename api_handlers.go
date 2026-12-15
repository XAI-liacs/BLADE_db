package main

import (
	filehandlers "XAI-liacs/BLADE_db/file_handlers"
	"XAI-liacs/BLADE_db/internal/database"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

type userContextKey struct{}

func GetUserFromContext(ctx context.Context) (database.User, bool) {
	user, ok := ctx.Value(userContextKey{}).(database.User)
	return user, ok
}

func (app *App) APIAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fields := strings.Fields(r.Header.Get("Authorization"))

		if len(fields) != 2 || fields[0] != "Bearer" {
			http.Error(w, "Invalid Authorization header", http.StatusUnauthorized)
			return
		}

		user, err := app.State.DB.GetUserWithAPIKey(r.Context(), fields[1])
		if err != nil {
			http.Error(w, "Unauthorized, no user with provided API key found.", http.StatusUnauthorized)
			return
		}

		ctx := context.WithValue(r.Context(), userContextKey{}, user)

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	type HealthIndicator struct {
		Health  string
		Version string
	}
	w.WriteHeader(http.StatusOK)

	health := HealthIndicator{
		Health:  "Ok",
		Version: "1.4.7",
	}

	jsonData, err := json.Marshal(health)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
	}
	fmt.Println(r.RemoteAddr, r.Pattern, r.Body)
	w.Write(jsonData)
}

func (app *App) submitHandler(w http.ResponseWriter, r *http.Request) {
	// Check who is uploading the file.
	user, err := app.authenticate(r, "html")
	if err != nil {
		http.Error(w, "Unauthorised access error: "+err.Error(), http.StatusUnauthorized)
		return
	}

	// Protect against accidentally huge uploads.
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadSize)
	defer r.Body.Close()

	filename := fmt.Sprintf("blade_db_%s", uuid.New().String()[:8])
	// Create the file in the system temp directory.
	path := filepath.Join(os.TempDir(), filename)
	if err := os.Mkdir(path, 0700); err != nil {
		http.Error(w, "failed to create temporary file"+path+" Error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	path = filepath.Join(path, "download.zip")
	file, err := os.Create(path)
	if err != nil {
		http.Error(w, "failed to create temporary file"+path+" Error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer file.Close()
	// Stream the upload directly to disk.
	_, err = io.Copy(file, r.Body)
	if err != nil {
		// Remove a potentially incomplete upload.
		http.Error(w, "failed to save upload", http.StatusInternalServerError)
		return
	}
	unzipped_path := filepath.Dir(path)

	unzip(path, unzipped_path)

	// transactional_state, err := app.State.GetTransactionalState(r.Context())
	// if err != nil {
	// 	http.Error(w, "Failed to create transactional db connection, Error: "+err.Error(), http.StatusInternalServerError)
	// 	return
	// }
	errs := filehandlers.ImportAllExperimentUnder(unzipped_path, app.State, r.Context(), user)
	if len(errs) != 0 {
		var builder strings.Builder

		for _, error_info := range errs {
			builder.WriteString("\t")
			builder.WriteString(error_info.Error())
			builder.WriteString("\n")
		}
		http.Error(w, "Failed to save to db: \n"+builder.String(), http.StatusInternalServerError)
		fmt.Println("Error Importing Experiments by " + user.Name + " :" + builder.String())
		return
	} else {
		// Clean up directory on success, let the directory be, if failure.
		temp_dir := filepath.Dir(path)
		os.RemoveAll(temp_dir)
	}
	log.Printf("Received file from %s: %s\n", user.Name, path)
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "Experiments Uploaded successfully.\n")
}

// Returns JSON data for problems filterable by:
//
//	Name: ?name_contains="String".
//
// Optimisation_Direction: ?optimisation_direction=min/max
func (app *App) problemHandler(w http.ResponseWriter, r *http.Request) {
	user, ok := GetUserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unauthorized, user data didn't reach endpoint handler", http.StatusUnauthorized)
		return
	}

	name := r.URL.Query().Get("name_contains")
	optimisationDirection := r.URL.Query().Get("optimisation_direction")
	fmt.Println("Name Contains: " + name + "\nOptimsiation Direction: " + optimisationDirection)
	problems, err := app.State.DB.GetProblemMetadata(r.Context(), database.GetProblemMetadataParams{
		UserID: user.ID,
		NameContains: sql.NullString{
			String: name,
			Valid:  name != "",
		},
		OptimisationDirection: sql.NullString{
			String: optimisationDirection,
			Valid:  optimisationDirection != "",
		},
	})

	if err != nil {
		http.Error(w, "Internal Server Error: Database error", http.StatusInternalServerError)
		return
	}

	type ProblemMetadata struct {
		ID           uuid.UUID `json:"id"`
		Name         string    `json:"name"`
		Hash         string    `json:"hash"`
		Minimisation bool      `json:"minimisation"`
	}

	wrapper := struct {
		Problems []ProblemMetadata `json:"problems"`
	}{
		Problems: make([]ProblemMetadata, 0, len(problems)),
	}

	for _, problem := range problems {

		wrapper.Problems = append(wrapper.Problems, ProblemMetadata{
			ID:           problem.ID,
			Name:         problem.Name,
			Hash:         problem.Hash,
			Minimisation: problem.Minimisation,
		})
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(wrapper); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode problem metadata: %v", err)
	}
}

// Returns JSON data for a problem with problem id given by /problems/{problem_Id}
func (app *App) problemInfoHandler(w http.ResponseWriter, r *http.Request) {
	user, ok := GetUserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unauthorized, user data didn't reach endpoint handler", http.StatusUnauthorized)
		return
	}
	problemID_string := r.PathValue("problem_Id")
	problemID, err := uuid.Parse(problemID_string)
	if err != nil {
		http.Error(w, "Invalid uuid "+problemID_string, http.StatusBadRequest)
		return
	}
	problem, err := app.State.DB.GetProblemInfoForID(r.Context(), database.GetProblemInfoForIDParams{
		UserID: user.ID,
		ID:     problemID,
	})
	if err != nil {
		http.Error(w, "Internal Server Error: Database error", http.StatusInternalServerError)
		return
	}

	type ProblemData struct {
		ID           uuid.UUID       `json:"id"`
		Name         string          `json:"name"`
		Hash         string          `json:"hash"`
		Prompt       string          `json:"prompt"`
		Evaluator    string          `json:"evaluator"`
		Minimisation bool            `json:"minimisation"`
		Config       json.RawMessage `json:"config"`
		Tags         []string        `json:"tags"`
	}

	var config json.RawMessage

	if problem.Config.Valid {
		config = problem.Config.RawMessage
	}

	problem_parsable := ProblemData{
		ID:           problem.ID,
		Name:         problem.Name,
		Hash:         problem.Hash,
		Prompt:       problem.Hash,
		Evaluator:    problem.Evaluator,
		Minimisation: problem.Minimisation,
		Config:       config,
		Tags:         problem.Tags,
	}

	if err := json.NewEncoder(w).Encode(problem_parsable); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode problem metadata: %v", err)
	}
}
