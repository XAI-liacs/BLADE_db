package main

import (
	"XAI-liacs/BLADE_db/authentication"
	"XAI-liacs/BLADE_db/components"
	"XAI-liacs/BLADE_db/internal/database"
	"crypto/sha256"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Pass with write context...
func (app *App) signUpHandler(w http.ResponseWriter, r *http.Request) {
	var err error

	transactional_state, err := app.State.GetTransactionalState(r.Context())

	if err != nil {
		http.Error(w, "Unable to start transaction: "+err.Error(), http.StatusInternalServerError)
		return
	}

	err = r.ParseForm()
	if err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	username := r.FormValue("username")
	password := r.FormValue("password")

	username_regex := regexp.MustCompile(`^[a-zA-Z0-9._-]{4,32}$`)
	if !username_regex.MatchString(username) {
		err := "Invalid User name, a user can name is alpha neumeric with '.', '_' and '-' symbols."
		login_page := components.LoginPage("signup", err)
		login_page.Render(r.Context(), w)
		return
	}

	if len(password) < 10 {
		err := "Password too short, need 10 or more characters."
		login_page := components.LoginPage("signup", err)
		login_page.Render(r.Context(), w)
		return
	}

	_, err = app.State.DB.GetUserNamed(r.Context(), username)
	if err == nil {
		err := "User already exists."
		login_page := components.LoginPage("signup", err)
		login_page.Render(r.Context(), w)
		return
	}
	pass_hash := sha256.Sum256([]byte(password))

	api_key, err := GenerateAPIKey()
	if err != nil {
		login_page := components.LoginPage("signup", "Unable to signup"+err.Error())
		login_page.Render(r.Context(), w)
		return
	}

	_, err = transactional_state.DB.CreateUser(r.Context(), database.CreateUserParams{
		ID:           uuid.New(),
		Name:         username,
		PasswordHash: pass_hash[:],
		ApiKey:       api_key,
		IsAdmin:      false,
	})
	if err != nil {
		err := "Unable to create user, " + err.Error()
		transactional_state.TX.Rollback()
		login_page := components.LoginPage("signup", err)
		login_page.Render(r.Context(), w)
		return
	}
	if err := transactional_state.TX.Commit(); err != nil {
		http.Error(w, "Unable to commit user creation: "+err.Error(), http.StatusInternalServerError)
		return
	}
	login_page := components.LoginPage("login", "")
	login_page.Render(r.Context(), w)
}

func (app *App) loginHandler(w http.ResponseWriter, r *http.Request) {
	err := r.ParseForm()
	if err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	username := r.FormValue("username")
	password := r.FormValue("password")
	db_user, err := app.State.DB.GetUserNamed(r.Context(), username)
	if err != nil {
		http.Error(w, "User not signed up.", http.StatusBadRequest)
		return
	}
	pass_hash := sha256.Sum256([]byte(password))

	if pass_hash != [32]byte(db_user.PasswordHash) {
		http.Error(w, "Incorrect password.", http.StatusBadRequest)
		return
	}
	expiration_time := (60 * time.Hour * 24)
	jwt_token, err := authentication.MakeJWT(db_user.ID, expiration_time)
	if err != nil {
		http.Error(w, "Unable to create web token, "+err.Error(), http.StatusInternalServerError)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     "Bearer",
		Value:    jwt_token,
		Path:     "/",
		HttpOnly: true,  //Security against js.
		Secure:   false, // HTTPS only #TODO: set true when deploying.
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(expiration_time),
	})

	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func logoutHandler(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     "Bearer",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   false,
		SameSite: http.SameSiteLaxMode,
	})

	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (app *App) homeHandler(w http.ResponseWriter, r *http.Request) {
	_, err := app.authenticate(r, "html")
	if err != nil {
		fmt.Println(err.Error())
		tmpl := components.LoginPage("signup", "")
		tmpl.Render(r.Context(), w)
		return
	}
	tmpl, err := template.ParseFiles("frontend/index.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	tmpl.Execute(w, nil)
}

func (app *App) HandleHtmlExperiment(w http.ResponseWriter, r *http.Request) {
	component := components.EmptyExperiment()
	user, err := app.authenticate(r, "html")
	if err != nil {
		component.Render(r.Context(), w)
		return
	}
	filter := r.URL.Query().Get("visibility")
	sort := r.URL.Query().Get("sort")
	sort = strings.ToLower(sort)
	sort = strings.ReplaceAll(sort, " ", "_")

	experiments := make([]database.Experiment, 0)
	switch filter {
	case "Personal":
		experiments, err = app.State.DB.GetPrivateExperimentsForUser(r.Context(), database.GetPrivateExperimentsForUserParams{
			UserID:     user.ID,
			SortColumn: sort,
		})
	case "Public":
		experiments, err = app.State.DB.GetPublicExperiments(r.Context(), sort)
	default:
		experiments, err = app.State.DB.GetAllExperimentsForUser(r.Context(), database.GetAllExperimentsForUserParams{
			UserID:     user.ID,
			SortColumn: sort,
		})
	}
	if err != nil {
		component.Render(r.Context(), w)
		log.Println("Unable to fetch experiments for url request " + r.URL.String() + " Error: " + err.Error())
		return
	}

	if len(experiments) == 0 {
		component.Render(r.Context(), w)
	}

	experiment_list := components.ExperimentList(experiments)
	experiment_list.Render(r.Context(), w)
}

func (app *App) HandleRunCells(w http.ResponseWriter, r *http.Request) {
	user, err := app.authenticate(r, "html")
	if err != nil {
		log.Println("Got unauthorised access to /html/run" + err.Error())
		http.Error(w, "Unauthorised access.", http.StatusUnauthorized)
		return
	}

	experiment_id, err := uuid.Parse(r.URL.Query().Get("experiment_id"))
	log.Println("Request URL:", r.URL.String())
	if err != nil {
		log.Println("Query error in /html/run" + err.Error())
		http.Error(w, "Bad access error, expected /html/runs?experiment_id=<some uuid>", http.StatusBadRequest)
		return
	}

	ownership_map, err := app.State.DB.GetUsersAndVisibilityOfExperiment(r.Context(), experiment_id)
	if err != nil {
		log.Println("Got error loading viewability in /html/run: ", err.Error())
		http.Error(w, "DB error.", http.StatusInternalServerError)
		return
	}
	if !(slices.Contains(ownership_map.UserIds, user.ID) || ownership_map.IsPublic) {
		http.Error(w, "Unauthorised access", http.StatusInternalServerError)
		return
	}

	runs, err := app.State.DB.GetRunsForExperiment(r.Context(), experiment_id)
	if err != nil {
		log.Println("Got error loading runs for expreriment "+experiment_id.String()+" in /html/run: ", err.Error())
		http.Error(w, "DB access error.", http.StatusInternalServerError)
		return
	}
	runCells := components.RunCells(runs, experiment_id, slices.Contains(ownership_map.UserIds, user.ID), ownership_map.IsPublic)
	runCells.Render(r.Context(), w)
}

func (app *App) HandleHtmlRunData(w http.ResponseWriter, r *http.Request) {
	component := components.EmptyRightPanel("No runs selected.")

	app.authenticate(r, "html")

	runID, err := uuid.Parse(r.URL.Query().Get("run_id"))
	if err != nil {
		component.Render(r.Context(), w)
		return
	}

	solutions, err := app.State.DB.GetSolutionsForRun(r.Context(), runID)
	if err != nil {
		fmt.Println(err.Error())
		component.Render(r.Context(), w)
		return
	}

	conversationLog, err := app.State.DB.GetConversationLog(r.Context(), runID)
	if err != nil {
		conversationLog = []database.GetConversationLogRow{}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	components.RunData(runID, solutions, conversationLog).Render(r.Context(), w)
}

func (app *App) HandleHtmlVisibilityToggle(w http.ResponseWriter, r *http.Request) {
	_, err := app.authenticate(r, "html")
	if err != nil {
		log.Println("Got unauthorised access to /html/togle_visibility" + err.Error())
		http.Error(w, "Unauthorised access.", http.StatusUnauthorized)
		return
	}
	experiment_id, err := uuid.Parse(r.URL.Query().Get("experiment_id"))
	log.Println("Request URL:", r.URL.String())
	if err != nil {
		log.Println("Query error in /html/togle_visibility" + err.Error())
		http.Error(w, "Bad access error, expected /html/toggle_visibility?experiment_id=<some uuid>", http.StatusBadRequest)
		return
	}

	transaction_state, err := app.State.GetTransactionalState(r.Context())
	if err != nil {
		log.Println("Unable to instantiate transaction DB connection in /html/toggle_visibility: " + err.Error())
		http.Error(w, "Internal DB error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	defer transaction_state.TX.Commit()

	visibility, err := app.State.DB.ToggleExperimentVisibility(r.Context(), experiment_id)
	if err != nil {
		app.State.TX.Rollback()
		log.Println("Unable to instantiate DB connection in /html/toggle_visibility: " + err.Error())
		http.Error(w, "Internal DB error: "+err.Error(), http.StatusInternalServerError)
	}

	button := components.VisibilityIndicator(experiment_id, visibility)

	if err := button.Render(r.Context(), w); err != nil {
		http.Error(w, "Failed to render visibility indicator", http.StatusInternalServerError)
		return
	}
}

// Modal Handlers.
func (app *App) HandleHtmlContributors(w http.ResponseWriter, r *http.Request) {
	_, err := app.authenticate(r, "html")
	if err != nil {
		log.Println("Got unauthorised access to /html/contributors" + err.Error())
		http.Error(w, "Unauthorised access.", http.StatusUnauthorized)
		return
	}
	run_id, err := uuid.Parse(r.URL.Query().Get("run_id"))
	if err != nil {
		log.Println("Query error in /html/contributors" + err.Error())
		http.Error(w, "Bad access error, expected /html/contributors?run_id=<some uuid>", http.StatusBadRequest)
		return
	}

	methods, err := app.State.DB.GetMethodsForRun(r.Context(), run_id)
	if err != nil {
		log.Println("Unable to get methods for /html/contributors: " + err.Error())
		http.Error(w, "Internal DB error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	llms, err := app.State.DB.GetLLMForRun(r.Context(), run_id)
	if err != nil {
		log.Println("Unable to get LLMs for /html/contributors: " + err.Error())
		http.Error(w, "Internal DB error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	modalView := components.ContributorsView(methods, llms)
	if err := modalView.Render(r.Context(), w); err != nil {
		http.Error(w, "Failed to render visibility indicator", http.StatusInternalServerError)
		return
	}
}

func (app *App) HandleHtmlLLMsForMethod(w http.ResponseWriter, r *http.Request) {
	_, err := app.authenticate(r, "html")
	if err != nil {
		log.Println("Got unauthorised access to /html/llms_for_method" + err.Error())
		http.Error(w, "Unauthorised access.", http.StatusUnauthorized)
		return
	}
	method_id, err := uuid.Parse(r.URL.Query().Get("method_id"))
	if err != nil {
		log.Println("Query error in /html/llms_for_method" + err.Error())
		http.Error(w, "Bad access error, expected /html/llms_for_method?method_id=<some uuid>", http.StatusBadRequest)
		return
	}

	llms, err := app.State.DB.GetLLMsForMethod(r.Context(), method_id)
	if err != nil {
		log.Println("Unable to get methods for /html/llms_for_method: " + err.Error())
		http.Error(w, "Internal DB error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	methods := make([]database.Method, 0)
	modalView := components.ContributorsView(methods, llms)
	if err := modalView.Render(r.Context(), w); err != nil {
		http.Error(w, "Failed to render visibility indicator", http.StatusInternalServerError)
		return
	}
}

func (app *App) HandleHtmlLineagePlot(w http.ResponseWriter, r *http.Request) {
	_, err := app.authenticate(r, "html")
	if err != nil {
		log.Println("Got unauthorised access to /html/contributors" + err.Error())
		http.Error(w, "Unauthorised access.", http.StatusUnauthorized)
		return
	}

	run_id, err := uuid.Parse(r.URL.Query().Get("run_id"))
	if err != nil {
		empty_view := components.EmptyRightPanel("Invalid or non-existent run_id provided in query, `" + r.URL.Query().Get("run_id") + "`.")
		_ = empty_view.Render(r.Context(), w)
		return
	}
	solutions, err := app.State.DB.GetSolutionsForRun(r.Context(), run_id)
	if err != nil {
		empty_view := components.EmptyRightPanel("Couldn't fetch solutions for run_id `" + r.URL.Query().Get("run_id") + "`.")
		_ = empty_view.Render(r.Context(), w)
		return
	}
	// Generate and render plotly.
	lineage_plot := components.LineagePlot(solutions)
	lineage_plot.Render(r.Context(), w)
}

// LLM Handlers.
func (app *App) HandleHtmlLLMCell(w http.ResponseWriter, r *http.Request) {
	_, err := app.authenticate(r, "html")
	empty_view := components.EmptyRightPanel("No relevant LLMs found...")
	if err != nil {
		http.Error(w, "Unable to authorise user: "+err.Error(), http.StatusUnauthorized)
		return
	}

	filter := r.URL.Query().Get("llm-type")
	filter = strings.ToLower(filter)

	sort := r.URL.Query().Get("sort")

	llms := make([]database.GetAllLLMsRow, 0)
	local_llms := make([]database.GetLocalLLMsRow, 0)
	cloud_llms := make([]database.GetCloudLLMsRow, 0)
	switch filter {
	case "all":
		llms, err = app.State.DB.GetAllLLMs(r.Context(), sort)
	case "local":
		local_llms, err = app.State.DB.GetLocalLLMs(r.Context(), sort)
		for _, local_llm := range local_llms {
			llms = append(llms, database.GetAllLLMsRow{
				Model:      local_llm.Model,
				UsageCount: local_llm.UsageCount,
				Type:       local_llm.Type,
			})
		}
	case "cloud":
		cloud_llms, err = app.State.DB.GetCloudLLMs(r.Context(), sort)
		for _, cloud_llm := range cloud_llms {
			llms = append(llms, database.GetAllLLMsRow{
				Model:      cloud_llm.Model,
				UsageCount: cloud_llm.UsageCount,
				Type:       cloud_llm.Type,
			})
		}
	default:
		empty_view.Render(r.Context(), w)
	}
	if err != nil {
		empty_view = components.EmptyRightPanel("Error occured: " + err.Error())
		log.Println("Got error rendering LLM Cells: " + err.Error())
		empty_view.Render(r.Context(), w)
		return
	}
	if len(llms) == 0 {
		empty_view.Render(r.Context(), w)
	}
	llm_cells := components.LLMList(llms)
	llm_cells.Render(r.Context(), w)
}

func (app *App) HandleLLMData(w http.ResponseWriter, r *http.Request) {
	// user, err := app.authenticate(r, "html")   //Authenticate if data can somehow be related to the experiments, else no need.
	// if err != nil {
	// 	empty_view := components.EmptyRightPanel("Authorisation error...")
	// 	empty_view.Render(r.Context(), w)
	// 	http.Error(w, "Unable to authorise user: "+err.Error(), http.StatusUnauthorized)
	// 	return
	// }
	model := r.URL.Query().Get("model")
	llm_info, err := app.State.DB.GetLLMSolutionCounts(r.Context(), model)
	if err != nil {
		empty_view := components.EmptyRightPanel("Unable to fetch data for model " + model + "...")
		empty_view.Render(r.Context(), w)
		http.Error(w, "Unable to fetch data: "+err.Error(), http.StatusInternalServerError)
		return
	}
	llm_info_presentation := components.LLMDataPresentation(llm_info)
	llm_info_presentation.Render(r.Context(), w)
}

// Method Handlers.
func (app *App) HandleHtmlMethodCell(w http.ResponseWriter, r *http.Request) {
	_, err := app.authenticate(r, "html")
	empty_view := components.EmptyRightPanel("No relevant Methods found...")
	if err != nil {
		http.Error(w, "Unable to authorise user: "+err.Error(), http.StatusUnauthorized)
		return
	}

	sort := r.URL.Query().Get("sort")
	// sort = strings.ToLower(sort)

	methods, err := app.State.DB.GetMethodsInfo(r.Context(), sort)
	if err != nil {
		empty_view = components.EmptyRightPanel("Error occured: " + err.Error())
		log.Println("Got error rendering Method Cells: " + err.Error())
		empty_view.Render(r.Context(), w)
		return
	}
	if len(methods) == 0 {
		empty_view.Render(r.Context(), w)
	}
	llm_cells := components.MethodList(methods)
	llm_cells.Render(r.Context(), w)
}

func (app *App) HandleHtmlMethodInfo(w http.ResponseWriter, r *http.Request) {
	fmt.Println("\t " + r.URL.String())
	name := r.URL.Query().Get("method")
	method_info, err := app.State.DB.GetMethodStats(r.Context(), name)
	if err != nil {
		empty_view := components.EmptyRightPanel("Unable to fetch data for method " + name + "...")
		empty_view.Render(r.Context(), w)
		http.Error(w, "Unable to fetch data: "+err.Error(), http.StatusInternalServerError)
		return
	}
	method_info_presentation := components.MethodDataPresentation(method_info)
	method_info_presentation.Render(r.Context(), w)
}

// Problem Handlers.
func (app *App) HandleHtmlProblemCell(w http.ResponseWriter, r *http.Request) {
	user, err := app.authenticate(r, "html")
	empty_view := components.EmptyRightPanel("No relevant Methods found...")
	if err != nil {
		http.Error(w, "Unable to authorise user: "+err.Error(), http.StatusUnauthorized)
		return
	}

	sort := r.URL.Query().Get("sort")

	problems, err := app.State.DB.GetVisibleProblemsforUser(r.Context(), database.GetVisibleProblemsforUserParams{
		UserID: user.ID,
		SortBy: sort,
	})
	if err != nil {
		empty_view = components.EmptyRightPanel("Error occured: " + err.Error())
		log.Println("Got error rendering Method Cells: " + err.Error())
		empty_view.Render(r.Context(), w)
		return
	}
	if len(problems) == 0 {
		empty_view.Render(r.Context(), w)
	}
	llm_cells := components.ProblemList(problems)
	llm_cells.Render(r.Context(), w)
}

func (app *App) HandleHtmlProblemInfo(w http.ResponseWriter, r *http.Request) {
	fmt.Println("\t " + r.URL.String())
	id, err := uuid.Parse(r.URL.Query().Get("problem"))
	problem_info, err := app.State.DB.GetProblemInfo(r.Context(), id)
	if err != nil {
		empty_view := components.EmptyRightPanel("Unable to fetch data for problem " + id.String() + "...")
		empty_view.Render(r.Context(), w)
		http.Error(w, "Unable to fetch data: "+err.Error(), http.StatusInternalServerError)
		return
	}
	method_info_presentation := components.ProblemDataPresentation(problem_info)
	method_info_presentation.Render(r.Context(), w)
}

// Dashboard Handlers.
func (app *App) HandleHtmlDashboard(w http.ResponseWriter, r *http.Request) {
	user, err := app.authenticate(r, "html")
	if err != nil {
		http.Error(w, "Unable to authorise user: "+err.Error(), http.StatusUnauthorized)
		return
	}
	user_dashboard := components.Dashboard(user)
	user_dashboard.Render(r.Context(), w)
}

func (app *App) HandleHtmlDefaultUserVisibility(w http.ResponseWriter, r *http.Request) {
	user, err := app.authenticate(r, "html")
	if err != nil {
		http.Error(w, "Unable to authorise user: "+err.Error(), http.StatusUnauthorized)
		return
	}
	writerContext, err := app.State.GetTransactionalState(r.Context())
	defer writerContext.TX.Commit()
	if err != nil {
		http.Error(w, "Unable to get DB writer context: "+err.Error(), http.StatusInternalServerError)
		writerContext.TX.Rollback()
		return
	}

	if err = writerContext.DB.SetDefaultVisibility(r.Context(), database.SetDefaultVisibilityParams{
		ID:                user.ID,
		DefaultVisibility: !user.DefaultVisibility,
	}); err != nil {
		http.Error(w, "Unable to get update default visibility: "+err.Error(), http.StatusInternalServerError)
		return
	}

	user_dashboard := components.DefaultVisibility(!user.DefaultVisibility) //Relect DB change in fetched object..
	user_dashboard.Render(r.Context(), w)
}

func (app *App) handleChangeAPIKey(w http.ResponseWriter, r *http.Request) {
	user, err := app.authenticate(r, "html")
	if err != nil {
		http.Error(w, "Unauthorised access: "+err.Error(), http.StatusUnauthorized)
		return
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
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(api))
}
