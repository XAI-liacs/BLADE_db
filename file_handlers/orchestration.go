package filehandlers

import (
	"XAI-liacs/BLADE_db/internal/config"
	"XAI-liacs/BLADE_db/internal/database"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sqlc-dev/pqtype"
)

/*
 * Implementing per experiment importation.
 * Each experiment that is properly implemented, is imported in db, others are rolled back.
 */
func ForkState(state *config.State, ctx context.Context) (*config.State, error) {
	tx, err := state.DB_pointer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}

	fork := *state
	fork.TX = tx
	fork.DB = state.DB.WithTx(tx)

	return &fork, nil
}

/*
 * ID mapping struct is used to map the real id with that of db_id.
 * The database in tables message, problem, method, tag & llm will return ID for the already available rows,
 * that are exact copy of the one being inserted.
 */
type ID_Mapping struct {
	FileID     uuid.UUID
	DatabaseID uuid.UUID
}

type ProgressImportData struct {
	Experiment ID_Mapping
	RunData    map[string]ID_Mapping //Directory -> DB_ID mapping.
}

/*
 * Imports experiment under a directory. Updates experiment, run, and experiment_run tables, while returning the associated db ids.
 *
 * ## Args
 *
 * - `project_path : string`: Path to the root of the experiment, i.e., path where `progress.json` exist for a given experiment.
 * - `for_user: database.User`: User data for visibility setup, sets experiment visibility to that of user's default visibility.
 * - `state: *State struct`: Contains db related functions.
 * - `db_scratch_pad: context.Context`: Allows for cancellable update of the database, if an error is encountered, context.cancel().
 *
 * ## Returns
 * - `progress_ids: ProgressImportData` for all future references.
 */
func ImportProgress(project_path string, for_user database.User, state *config.State, db_scratch_pad context.Context) (progress_info ProgressImportData, err error) {

	// Step 1: Check if provided path is actually pwd for experiment (root dir must contain `progress.json`)
	found_progress_json := false
	files_in_directory, err := os.ReadDir(project_path)
	if err != nil {
		return progress_info, err
	}
	for _, file := range files_in_directory {
		if file.Name() == "progress.json" {
			found_progress_json = true
			break
		}
	}

	if !found_progress_json {
		file_name := filepath.Join(project_path, "progress")
		return progress_info, fmt.Errorf("File %v not found.", file_name)
	}

	path_details := FileDetails{
		Root:   project_path,
		Suffix: "progress.json",
	}

	// Injest progress.
	progress := Progress{}
	progress_data, err := progress.Read(path_details)
	if err != nil {
		return progress_info, err
	}
	// Add experiment into DB
	// Check if experiment is already in the DB.
	experiment_already_imported, err := state.DB.CheckExperimentWithIDExists(db_scratch_pad, progress_data.progressData.ID)
	if err != nil {
		return progress_info, err
	}
	// Set Default visibility for experiment.
	progress_data.progressData.IsPublic = for_user.DefaultVisibility
	id, err := state.DB.CreateExperiment(db_scratch_pad, progress_data.progressData)
	if err != nil {
		return progress_info, err
	}

	progress_info.Experiment = ID_Mapping{
		FileID:     progress_data.progressData.ID,
		DatabaseID: id,
	}

	if experiment_already_imported {
		return progress_info, nil
	}

	progress_info.RunData = make(map[string]ID_Mapping)

	// Injest runs.
	for sub_directory, run := range progress_data.runData {
		run_id, err := state.DB.CreateRun(db_scratch_pad, run)
		if err != nil {
			return progress_info, err
		}

		absolute_path := filepath.Join(path_details.Root, sub_directory)

		progress_info.RunData[absolute_path] = ID_Mapping{
			FileID:     run.ID,
			DatabaseID: run_id,
		}
	}

	// Join run with experiment:
	for _, run_id := range progress_info.RunData {
		err = state.DB.CreateExperimentRun(db_scratch_pad, database.CreateExperimentRunParams{
			ExperimentID: progress_info.Experiment.DatabaseID,
			RunID:        run_id.DatabaseID,
		})
		if err != nil {
			return
		}
	}
	return
}

/*
 * Imports Solution under a directory. Updates solution, solution_parent_child and run_solution tables, while returning the associated db ids.
 *
 * ## Args
 *
 * - `path_descriptor : FileDetails`: Path to the root of the run, with Suffix=log.jsonl.
 * - `run_id : uuid.UUID[16]`: DB ID of the imported run; associated with the solution (see key, value pair of ProgressImportData.RunData)
 * - `state: *State struct`: Contains db related functions.
 * - `db_scratch_pad: context.Context`: Allows for cancellable update of the database, if an error is encountered, context.cancel().
 *
 * ## Returns
 * - `solution_ids: []ID_Mapping` for all future references.
 */
func ImportSolution(path_descriptor FileDetails, run_id uuid.UUID, state *config.State, db_scratch_pad context.Context) (solution_ids []ID_Mapping, err error) {
	// Import all the solutions.
	sl := SolutionLog{}

	solutions, err := sl.Read(path_descriptor)
	if err != nil {
		return
	}
	solution_ids = make([]ID_Mapping, 0)

	solution_id_mappings := make(map[uuid.UUID]uuid.UUID) // Solution file to db id mapping to build childparent table.
	for _, solution := range solutions {
		fitness_raw_data, err := json.Marshal(solution.Fitness)
		if err != nil {
			return solution_ids, fmt.Errorf("Unable to serialise fitness data (%v), error: %s", solution.Fitness, err.Error())
		}
		metadata, err := json.Marshal(solution.Metadata)
		if err != nil {
			return solution_ids, fmt.Errorf("Unable to serialise metadata data (%v), error: %s", solution.Metadata, err.Error())
		}
		id, err := state.DB.CreateSolution(db_scratch_pad, database.CreateSolutionParams{
			ID:          solution.ID,
			Name:        sql.NullString{String: solution.Name, Valid: true},
			Description: sql.NullString{String: solution.Description, Valid: true},
			Generation:  sql.NullInt32{Int32: int32(OptionalUnwrap(solution.Generation)), Valid: solution.Generation != nil},
			Code:        sql.NullString{String: solution.Code, Valid: true},
			Metadata:    pqtype.NullRawMessage{RawMessage: metadata, Valid: len(metadata) > 2},
			Feedback:    sql.NullString{String: solution.Feedback, Valid: len(solution.Feedback) > 0},
			Fitness:     pqtype.NullRawMessage{RawMessage: fitness_raw_data, Valid: len(fitness_raw_data) > 2},
		})
		if err != nil {
			return solution_ids, err
		}

		err = state.DB.CreateRunSolution(db_scratch_pad, database.CreateRunSolutionParams{
			RunID:      run_id,
			SolutionID: id,
		})
		if err != nil {
			return solution_ids, err
		}

		solution_ids = append(solution_ids, ID_Mapping{
			FileID:     solution.ID,
			DatabaseID: id,
		})
		solution_id_mappings[solution.ID] = id
	}

	// Populate parent-child relationship.
	for _, solution := range solutions {
		for _, parent_id := range solution.ParentIDs {
			db_pid := solution_id_mappings[parent_id]
			db_child_id := solution_id_mappings[solution.ID]
			err = state.DB.CreateParentChild(db_scratch_pad, database.CreateParentChildParams{
				ParentID: db_pid,
				ChildID:  db_child_id,
			})
			if err != nil {
				return solution_ids, err
			}
		}
	}
	return solution_ids, nil
}

/*
 * Imports Problem under a directory. Updates problem, tags and problem_tags tables, while returning the associated db ids.
 *
 * ## Args
 *
 * - `path_descriptor : FileDetails`: Path to the root of the run, with Suffix=problem.json.
 * - `state: *State struct`: Contains db related functions.
 * - `db_scratch_pad: context.Context`: Allows for cancellable update of the database, if an error is encountered, context.cancel().
 *
 * ## Returns
 * - `solution_ids: []ID_Mapping` for all future references.
 */
type ProblemTag struct {
	ProblemIdentifier ID_Mapping
	TagIdentifiers    map[string]ID_Mapping //Tag to problem_id
}

func ImportProblem(path_descriptor FileDetails, state *config.State, db_scratch_pad context.Context) (problem_descriptor ProblemTag, err error) {
	p := Problem{}
	problem_content, err := p.Read(path_descriptor)
	if err != nil {
		return
	}
	problem_id, err := state.DB.CreateProblem(db_scratch_pad, problem_content.Problem)
	if err != nil {
		return
	}

	problem_descriptor.ProblemIdentifier = ID_Mapping{
		FileID:     problem_content.Problem.ID,
		DatabaseID: problem_id,
	}

	problem_descriptor.TagIdentifiers = make(map[string]ID_Mapping)
	for _, tag := range problem_content.Tags {
		id, err := state.DB.CreateTag(db_scratch_pad, tag)
		if err != nil {
			return problem_descriptor, err
		}
		err = state.DB.ConnectTagProblem(db_scratch_pad, database.ConnectTagProblemParams{
			ProblemID: problem_id,
			TagID:     id,
		})
		if err != nil {
			return problem_descriptor, err
		}
		problem_descriptor.TagIdentifiers[tag.Tag] = ID_Mapping{
			FileID:     tag.ID,
			DatabaseID: id,
		}
	}
	return problem_descriptor, nil
}

/*
 * Imports method under a directory. Updates method table, while returning the associated db ids.
 *
 * ## Args
 *
 * - `path_descriptor : FileDetails`: Path to the root of the run, with Suffix=method.json.
 * - `state: *State struct`: Contains db related functions.
 * - `db_scratch_pad: context.Context`: Allows for cancellable update of the database, if an error is encountered, context.cancel().
 *
 * ## Returns
 * - `method_id_mapping: ID_Mapping` for all future references.
 */

func ImportMethod(path_descriptor FileDetails, state *config.State, db_scratch_pad context.Context) (method_id_mapping ID_Mapping, err error) {
	m := Method{}
	method_content, err := m.Read(path_descriptor)
	if err != nil {
		return
	}
	method_id, err := state.DB.CreateMethod(db_scratch_pad, method_content)
	if err != nil {
		return
	}

	method_id_mapping = ID_Mapping{
		FileID:     method_content.ID,
		DatabaseID: method_id,
	}
	return method_id_mapping, nil
}

/*
 * Imports llms under a directory. Updates method table, while returning the associated db ids.
 *
 * ## Args
 *
 * - `path_descriptor : FileDetails`: Path to the root of the run, with Suffix=llm.json.
 * - `state: *State struct`: Contains db related functions.
 * - `db_scratch_pad: context.Context`: Allows for cancellable update of the database, if an error is encountered, context.cancel().
 *
 * ## Returns
 * - `llm_id_mappings: map[sting]ID_Mapping` for all future references (llm_model_name -> db_uuid mapping)
 */

func ImportLLM(path_descriptor FileDetails, state *config.State, db_scratch_pad context.Context) (llm_id_mappings map[string]ID_Mapping, err error) {
	l := LLM{}
	llm_id_mappings = make(map[string]ID_Mapping)
	llm_content, err := l.Read(path_descriptor)
	if err != nil {
		return
	}
	for _, llm := range llm_content {
		llm_id, err := state.DB.CreateLLM(db_scratch_pad, llm)
		if err != nil {
			return llm_id_mappings, err
		}
		llm_id_mappings[llm.Model] = ID_Mapping{
			FileID:     llm.ID,
			DatabaseID: llm_id,
		}
	}
	return llm_id_mappings, nil
}

/*
 * Imports conversationlog under a run directory. Updates messages, conversation_log.
 *
 * ## Args
 *
 * - `path_descriptor : FileDetails`: Path to the root of the run, with Suffix=conversationlog.json.
 * - `run_id: uuid.UUID`: database id of run table for associate run log.
 * - `method_id: uuid.UUID`: database id of method table for associate run log.
 * - `llm_lookup: map[string]uuid.UUID`: llm.model -> llm.id mapping for database id of llms table for associate run log.
 * - `state: *State struct`: Contains db related functions.
 * - `db_scratch_pad: context.Context`: Allows for cancellable update of the database, if an error is encountered, context.cancel().
 *
 * ## Returns
 * - `llm_id_mappings: []ID_Mapping` for all future references.
 */

func ImportConversationLog(path_descriptor FileDetails, run_id, method_id uuid.UUID, llm_lookup map[string]ID_Mapping, state *config.State, db_scratch_pad context.Context) (err error) {
	cl := ConversationLog{}
	conversation_data, err := cl.Read(path_descriptor)
	if err != nil {
		return err
	}

	for index, chat_message := range conversation_data {
		hash := sha256.Sum256([]byte(chat_message.Content))
		message_id, err := state.DB.CreateMessage(db_scratch_pad, database.CreateMessageParams{
			ID:      uuid.New(),
			Message: chat_message.Content,
			Hash:    hash[:],
		})
		conversation_data[index].Database_ID = message_id
		if err != nil {
			return err
		}
	}
	for _, chat_message := range conversation_data {
		role_id := uuid.Nil
		if chat_message.Role == "client" {
			role_id = method_id
		} else {
			llm_id, ok := llm_lookup[chat_message.Role]
			if !ok {
				return errors.New(chat_message.Role + " not int llm map: " + fmt.Sprintf("%v", llm_lookup))
			}
			role_id = llm_id.DatabaseID
		}
		row := database.CreateConversationLogParams{
			RunID:     run_id,
			MessageID: chat_message.Database_ID,
			MethodID:  uuid.NullUUID{UUID: role_id, Valid: chat_message.Role == "client"},
			LlmID:     uuid.NullUUID{UUID: role_id, Valid: chat_message.Role != "client"},
			CreatedAt: chat_message.Time.Time,
		}
		err = state.DB.CreateConversationLog(db_scratch_pad, row)
		if err != nil {
			return fmt.Errorf("Unable to insert %v into conversation_log, error: %s", row, err.Error())
		}
	}
	return nil
}

// Once Methods and LLM tables are updated, connect them.
func ConnectMethodLLMs(method_id_mapping ID_Mapping, llm_id_mappings map[string]ID_Mapping, state *config.State, db_scratch_pad context.Context) (err error) {
	for _, llm := range llm_id_mappings {
		err = state.DB.CreateMethodLLM(db_scratch_pad, database.CreateMethodLLMParams{
			MethodID: method_id_mapping.DatabaseID,
			LlmID:    llm.DatabaseID,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Once method, problem and run are imported, connect them in run_descriptor table.

func ConnectRunDescriptor(run_id, method_id, problem_id uuid.UUID, state *config.State, db_scratch_pad context.Context) (err error) {
	err = state.DB.CreateRunDescriptor(db_scratch_pad, database.CreateRunDescriptorParams{
		RunID:     run_id,
		MethodID:  method_id,
		ProblemID: problem_id,
	})
	return nil
}

// Put all of them together.
// 1) Find all the progress.json files in given directory.
// 2) Injest each of the experiments atomically.

/*
 * Complete import of the experiment, atomically..
 *
 * ## Args:
 * 	- `for_path: string` Path for directory with `progress.json` in it's root.
 *  - `state: &config.State: A transational instance of the state, for updating db, (state.TX != nil)
 *  - `ctx: context.Context` A context associated with the transaction, most likely r.Context().
 *  - `for_user_id: uuid.UUID, Used to associate the experiment with the uploader.
 *
 * ## Returns:
 * - `err: Err` Error encountered during import of the experiment, nil, if success.
 */
func ImportExperiment(for_path string, state *config.State, ctx context.Context, for_user database.User) (err error) {
	defer state.TX.Rollback()

	progress_info, err := ImportProgress(for_path, for_user, state, ctx) // progress_id, map[run_path]run_id
	if err != nil {
		return fmt.Errorf("Unable to import progress at path %s, error: %s", for_path, err.Error())
	}

	err = state.DB.ConnectUserwithExperiment(ctx, database.ConnectUserwithExperimentParams{
		UserID:       for_user.ID,
		ExperimentID: progress_info.Experiment.DatabaseID,
	})
	if err != nil {
		return errors.New("Unable to connect user " + for_user.ID.String() + " with experiment " + progress_info.Experiment.DatabaseID.String())
	}
	for run_path, run_id := range progress_info.RunData {
		path_descriptor := FileDetails{
			Root:   run_path,
			Suffix: "problem.json",
		}
		problem_descriptor, err := ImportProblem(
			path_descriptor,
			state,
			ctx)
		if err != nil {
			return fmt.Errorf("Unable to import problem at path %v, error: %s", path_descriptor, err.Error())
		}

		path_descriptor.Suffix = "llm.json"
		llm_map, err := ImportLLM(
			path_descriptor,
			state,
			ctx)
		if err != nil {
			return fmt.Errorf("Unable to import llms from path %v, error: %s", path_descriptor, err.Error())
		}

		path_descriptor.Suffix = "method.json"
		method_id, err := ImportMethod(
			path_descriptor,
			state,
			ctx)
		if err != nil {
			return fmt.Errorf("Unable to import method from path %v, error: %s", path_descriptor, err.Error())
		}

		path_descriptor.Suffix = "log.jsonl"
		_, err = ImportSolution(
			path_descriptor,
			run_id.DatabaseID,
			state,
			ctx)
		if err != nil {
			return fmt.Errorf("Unable to import solutions from path %v, error: %s", path_descriptor, err.Error())
		}

		path_descriptor.Suffix = "conversationlog.jsonl"
		err = ImportConversationLog(
			path_descriptor,
			run_id.DatabaseID,
			method_id.DatabaseID,
			llm_map,
			state,
			ctx)
		if err != nil {
			return fmt.Errorf("Unable to import conversationlog from path %v, error: %s", path_descriptor, err.Error())
		}

		err = ConnectMethodLLMs(
			method_id,
			llm_map,
			state,
			ctx)
		if err != nil {
			return fmt.Errorf("Unable to populate method_llm table error: %s", err.Error())
		}
		err = ConnectRunDescriptor(
			run_id.DatabaseID,
			method_id.DatabaseID,
			problem_descriptor.ProblemIdentifier.DatabaseID,
			state,
			ctx)
		if err != nil {
			return fmt.Errorf("Unable to populate run_descriptor table error: %s", err.Error())
		}
	}
	return state.TX.Commit()
}

/*
 * Complete import of the multiple experiments under a directory, atomitcally..
 *
 * ## Args:
 * 	- `for_path: string` Path for directory with `progress.json` in it's root.
 *  - `state: &config.State: A transational instance of the state, for updating db, (state.TX != nil)
 *  - `ctx: context.Context` A context associated with the transaction, most likely r.Context().
 *  - `for_user_id: uuid.UUID` used to connect the experiment with the uploader.
 *
 * ## Returns:
 * - `errs: []error` Errors encountered during import of the experiments, [], if success.
 */
func ImportAllExperimentUnder(
	directory string,
	state *config.State,
	ctx context.Context,
	for_user database.User,
) (errs []error) {

	var projects []string

	err := filepath.WalkDir(directory, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !d.IsDir() && d.Name() == "progress.json" {
			projects = append(projects, path)
		}

		return nil
	})

	if err != nil {
		return []error{err}
	}

	fmt.Println("Found experiments...." + strings.Join(projects, ", \n"))

	var successful []string
	errs = make([]error, 0)

	// Each experiment gets its own transaction.
	for _, project := range projects {
		path := filepath.Dir(project)

		fmt.Println("Importing " + path + "....")

		fork, err := ForkState(state, ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf(
				"unable to create transaction for %s: %w",
				path, err,
			))
			continue
		}

		// Import using the forked state.
		if err := ImportExperiment(path, fork, ctx, for_user); err != nil {
			errs = append(errs, fmt.Errorf(
				"import failed for %s: %w",
				path, err,
			))
			continue
		}

		successful = append(successful, project)
	}

	// Create a separate transaction for logging.
	logState, err := ForkState(state, ctx)
	if err != nil {
		return append(errs, fmt.Errorf(
			"unable to create logging transaction: %w", err,
		))
	}

	// Log successful imports.
	for _, project := range successful {
		if err := logState.DB.CreateLog(ctx, database.CreateLogParams{
			ID:          uuid.New(),
			Type:        "Experiment import success",
			Message:     fmt.Sprintf("Imported experiment from %s", project),
			DatabaseKey: state.DB_Path,
			CreatedAt:   time.Now(),
		}); err != nil {
			errs = append(errs, fmt.Errorf("unable to log successful import: %w", err))
		}
	}

	// Log failed imports.
	for _, importErr := range errs {
		if err := logState.DB.CreateLog(ctx, database.CreateLogParams{
			ID:          uuid.New(),
			Type:        "Experiment import error",
			Message:     importErr.Error(),
			DatabaseKey: state.DB_Path,
			CreatedAt:   time.Now(),
		}); err != nil {
			errs = append(errs, fmt.Errorf("unable to log import error: %w", err))
		}
	}

	if err := logState.TX.Commit(); err != nil {
		errs = append(errs, fmt.Errorf(
			"unable to commit logging transaction: %w", err,
		))
	}

	return errs
}
