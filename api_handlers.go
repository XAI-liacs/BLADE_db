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
	"time"

	"github.com/google/uuid"
)

type userContextKey struct{}

func GetUserFromContext(ctx context.Context) (database.GetUserWithAPIKeyRow, bool) {
	user, ok := ctx.Value(userContextKey{}).(database.GetUserWithAPIKeyRow)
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
		ID            uuid.UUID       `json:"id"`
		Name          string          `json:"name"`
		Hash          string          `json:"hash"`
		Prompt        string          `json:"prompt"`
		Evaluator     string          `json:"evaluator"`
		Minimisation  bool            `json:"minimisation"`
		Config        json.RawMessage `json:"config"`
		Tags          []string        `json:"tags"`
		ExperimentIds []uuid.UUID     `json:"associated_experiments"`
	}

	var config json.RawMessage

	if problem.Config.Valid {
		config = problem.Config.RawMessage
	}

	problem_parsable := ProblemData{
		ID:            problem.ID,
		Name:          problem.Name,
		Hash:          problem.Hash,
		Prompt:        problem.Hash,
		Evaluator:     problem.Evaluator,
		Minimisation:  problem.Minimisation,
		Config:        config,
		Tags:          problem.Tags,
		ExperimentIds: problem.ExperimentIds,
	}

	if err := json.NewEncoder(w).Encode(problem_parsable); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode problem metadata: %v", err)
	}
}

// Returns JSON data for basic methods metadata, grouped by source.:
// Methods is not expected to be a long list, filters not necessary.
//
//	Only provides metadata for methods that are visible to the user with api_key.
func (app *App) methodHandler(w http.ResponseWriter, r *http.Request) {
	user, ok := GetUserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unauthorized, user data didn't reach endpoint handler", http.StatusUnauthorized)
		return
	}

	methods, err := app.State.DB.GetMethodMetadataVisibleToUser(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Internal Server Error: Database error"+err.Error(), http.StatusInternalServerError)
		return
	}

	type Method struct {
		Source  string          `json:"source"`
		Methods json.RawMessage `json:"methods"`
	}

	wrapper := struct {
		Methods []Method `json:"method_metadata"`
	}{
		Methods: make([]Method, 0, len(methods)),
	}

	for _, method := range methods {
		codable_method := Method{
			Source:  method.Source,
			Methods: method.Methods,
		}
		wrapper.Methods = append(wrapper.Methods, codable_method)
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(wrapper); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode problem metadata: %v", err)
	}
}

// Returns the details about the method.
func (app *App) methodInfoHandler(w http.ResponseWriter, r *http.Request) {
	user, ok := GetUserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unauthorized, user data didn't reach endpoint handler", http.StatusUnauthorized)
		return
	}
	methodID_string := r.PathValue("method_Id")
	methodID, err := uuid.Parse(methodID_string)
	if err != nil {
		http.Error(w, "Invalid uuid "+methodID_string, http.StatusBadRequest)
		return
	}

	method_db, err := app.State.DB.GetMethodWithID(r.Context(), database.GetMethodWithIDParams{
		UserID:   user.ID,
		MethodID: methodID,
	})
	if err != nil {
		log.Println("Error fetching method in /methods/{method_ID}, " + err.Error())
		http.Error(w, "Couldn't find method "+methodID_string+" either the associated experiment is not public or it's not your experiment. ", http.StatusBadRequest)
		return
	}

	type Method struct {
		ID     uuid.UUID       `json:"id"`
		Name   string          `json:"name"`
		Hash   string          `json:"hash"`
		Source string          `json:"source"`
		Config json.RawMessage `json:"config"`
		Llms   json.RawMessage `json:"llms"`
	}

	method := Method{
		ID:     method_db.ID,
		Name:   method_db.Name,
		Hash:   method_db.Hash,
		Source: method_db.Source,
		Config: method_db.Config,
		Llms:   method_db.Llms,
	}
	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(method); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode problem metadata: %v", err)
	}
}

// Return all llms in the database, with success rate.
func (app *App) handleLLMs(w http.ResponseWriter, r *http.Request) {

	llms, err := app.State.DB.GetLLMGroupedByModel(r.Context())
	if err != nil {
		http.Error(w, "Cannot get llms: "+err.Error(), http.StatusInternalServerError)
		return
	}

	type LLMGrouped struct {
		Model string          `json:"model"`
		LLM   json.RawMessage `json:"llms"`
	}

	llm_encodable := make([]LLMGrouped, 0, len(llms))
	for _, llm := range llms {
		llm_encodable = append(llm_encodable, LLMGrouped{
			Model: llm.Model,
			LLM:   llm.Llms,
		})
	}
	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(llm_encodable); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode problem metadata: %v", err)
	}
}

// Returns the details about the LLM.
func (app *App) handleLLM(w http.ResponseWriter, r *http.Request) {
	_, ok := GetUserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unauthorized, user data didn't reach endpoint handler", http.StatusUnauthorized)
		return
	}
	llmID_string := r.PathValue("llm_Id")
	llmID, err := uuid.Parse(llmID_string)
	if err != nil {
		http.Error(w, "Invalid uuid "+llmID_string, http.StatusBadRequest)
		return
	}

	llm_db, err := app.State.DB.GetLLMByID(r.Context(), llmID)
	if err != nil {
		log.Println("Error fetching method in /llm/{llm_Id}, " + err.Error())
		http.Error(w, "Couldn't find method "+llmID_string+" either the associated experiment is not public or it's not your experiment. ", http.StatusBadRequest)
		return
	}

	type LLM struct {
		ID       uuid.UUID       `json:"id"`
		Model    string          `json:"model"`
		Hash     string          `json:"hash"`
		Hardware json.RawMessage `json:"hardware"`
		Config   json.RawMessage `json:"config"`
	}

	var hardware json.RawMessage

	if llm_db.Hardware.Valid {
		hardware = llm_db.Hardware.RawMessage
	}

	llm := LLM{
		ID:       llm_db.ID,
		Model:    llm_db.Model,
		Hash:     llm_db.Hash,
		Hardware: hardware,
		Config:   llm_db.Config,
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(llm); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode llms metadata: %v", err)
	}
}

// Experiments;
// Returns a list of experiments:
// TODO: Add filter and sorts:
// Filters: problem, method, llm, owner, budget_min/budget_max, dimension, tag, created_after, status, q (free text?).
// Sorting: sort=created_at|n_runs|best_fitness.
func (app *App) handleExperiments(w http.ResponseWriter, r *http.Request) {
	user, ok := GetUserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unauthorized, user data didn't reach endpoint handler", http.StatusUnauthorized)
		return
	}

	experiments, err := app.State.DB.GetAllExperimentsForUser(r.Context(), database.GetAllExperimentsForUserParams{
		UserID:     user.ID,
		SortColumn: "Name",
	})

	if err != nil {
		http.Error(w, "Unable to fetch experiments, "+err.Error(), http.StatusInternalServerError)
		return
	}

	type Experiment struct {
		ID        uuid.UUID `json:"id"`
		Name      string    `json:"name"`
		StartDate time.Time `json:"start_date"`
		EndDate   time.Time `json:"end_date"`
	}

	exportable_experiments := make([]Experiment, 0, len(experiments))

	for _, experiment := range experiments {
		exportable_experiment := Experiment{
			ID:        experiment.ID,
			Name:      experiment.Name,
			StartDate: experiment.StartDate,
			EndDate:   experiment.EndDate,
		}
		exportable_experiments = append(exportable_experiments, exportable_experiment)
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(exportable_experiments); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode llms metadata: %v", err)
	}
}

// Returns details about the experiment with given ID:
func (app *App) handleExperimentwithID(w http.ResponseWriter, r *http.Request) {
	user, ok := GetUserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unauthorized, user data didn't reach endpoint handler", http.StatusUnauthorized)
		return
	}

	experimentID_string := r.PathValue("experiment_Id")
	experimentID, err := uuid.Parse(experimentID_string)
	if err != nil {
		http.Error(w, "Invalid uuid "+experimentID_string, http.StatusBadRequest)
		return
	}

	experiment, err := app.State.DB.GetExperimentWithIDForUser(r.Context(), database.GetExperimentWithIDForUserParams{
		UserID: user.ID,
		ID:     experimentID,
	})

	if err != nil {
		http.Error(w, "Unable to fetch experiment "+experimentID_string+", "+err.Error(), http.StatusInternalServerError)
		return
	}

	type Experiment struct {
		ID        uuid.UUID `json:"id"`
		Name      string    `json:"name"`
		StartDate time.Time `json:"start_date"`
		EndDate   time.Time `json:"end_date"`
	}

	exportable_experiment := Experiment{
		ID:        experiment.ID,
		Name:      experiment.Name,
		StartDate: experiment.StartDate,
		EndDate:   experiment.EndDate,
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(exportable_experiment); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode llms metadata: %v", err)
	}
}

func (app *App) WhoAmI(w http.ResponseWriter, r *http.Request) {
	user, ok := GetUserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unautorized user, no user in the context.", http.StatusUnauthorized)
	}

	type User struct {
		ID                uuid.UUID `json:"id"`
		Name              string    `json:"name"`
		ApiKey            string    `json:"api_key"`
		DefaultVisibility bool      `json:"default_visibility_is_public"`
		IsAdmin           bool      `json:"is_admin"`
	}

	exportableUser := User{
		ID:                user.ID,
		Name:              user.Name,
		ApiKey:            user.ApiKey,
		DefaultVisibility: user.DefaultVisibility,
		IsAdmin:           user.IsAdmin,
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(exportableUser); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode user metadata: %v", err)
	}
}

func (app *App) UpdateAPI(w http.ResponseWriter, r *http.Request) {
	user, ok := GetUserFromContext(r.Context())
	if !ok {
		http.Error(w, "Unautorized user, no user in the context.", http.StatusUnauthorized)
	}

	api, err := GenerateAPIKey()
	if err != nil {
		http.Error(w, "Unable to generate key: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writerContext, err := app.State.GetTransactionalState(r.Context())
	defer writerContext.TX.Commit()

	if err != nil {
		writerContext.TX.Rollback()
		http.Error(w, "Unable to generate key: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if err = writerContext.DB.UpdateAPIKey(r.Context(), database.UpdateAPIKeyParams{
		ID:     user.ID,
		ApiKey: api,
	}); err != nil {
		writerContext.TX.Rollback()
		http.Error(w, "Unable to set api key: "+err.Error(), http.StatusInternalServerError)
		return
	}

	type User struct {
		ID                uuid.UUID `json:"id"`
		Name              string    `json:"name"`
		ApiKey            string    `json:"api_key"`
		DefaultVisibility bool      `json:"default_visibility_is_public"`
		IsAdmin           bool      `json:"is_admin"`
	}

	exportableUser := User{
		ID:                user.ID,
		Name:              user.Name,
		ApiKey:            api,
		DefaultVisibility: user.DefaultVisibility,
		IsAdmin:           user.IsAdmin,
	}

	w.Header().Set("Content-Type", "application/json")

	if err := json.NewEncoder(w).Encode(exportableUser); err != nil {
		// At this point headers/body may already have been written.
		// Log the error rather than attempting another HTTP response.
		log.Printf("Failed to encode user metadata: %v", err)
	}
}
