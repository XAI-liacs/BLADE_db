package main

import (
	"XAI-liacs/BLADE_db/internal/config"
	"fmt"
	"net/http"

	_ "github.com/lib/pq"
)

type App struct {
	State *config.State
}

func main() {
	state := config.GetContext("deployment")

	app := App{
		State: &state,
	}

	// preTestClear(app)

	mux := http.NewServeMux()

	mux.Handle("/frontend/",
		http.StripPrefix("/frontend/",
			http.FileServer(http.Dir("frontend")),
		),
	) //Serve scripts and styles as a filesystem downloadables.

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		app.homeHandler(w, r)
	})

	mux.HandleFunc("/dashboard", app.HandleHtmlDashboard)

	mux.HandleFunc("/html/logout", logoutHandler)
	mux.HandleFunc("/html/runs", app.HandleRunCells)
	mux.HandleFunc("/html/submit", app.submitHandler) // Used to upload an experiment file to the server.
	mux.HandleFunc("/html/llms", app.HandleHtmlLLMCell)
	mux.HandleFunc("/html/llm_info", app.HandleLLMData)
	mux.HandleFunc("/html/methods", app.HandleHtmlMethodCell)
	mux.HandleFunc("/html/run_data", app.HandleHtmlRunData)
	mux.HandleFunc("/html/update_api", app.handleChangeAPIKey)
	mux.HandleFunc("/html/experiments", app.HandleHtmlExperiment)
	mux.HandleFunc("/html/method_info", app.HandleHtmlMethodInfo)
	mux.HandleFunc("/html/lineage_plot", app.HandleHtmlLineagePlot)
	mux.HandleFunc("/html/contributors", app.HandleHtmlContributors)
	mux.HandleFunc("/html/problems", app.HandleHtmlProblemCell)
	mux.HandleFunc("/html/problem_info", app.HandleHtmlProblemInfo)
	mux.HandleFunc("/html/llms_for_method", app.HandleHtmlLLMsForMethod)
	mux.HandleFunc("/html/toggle_visibility", app.HandleHtmlVisibilityToggle)
	mux.HandleFunc("/html/toggle_default_visibility", app.HandleHtmlDefaultUserVisibility)

	mux.HandleFunc("/health", healthHandler) // Health check, returns ok, and supported blade verison as response.

	mux.HandleFunc("/signup", app.signUpHandler) // Used to Signup as a user.
	mux.HandleFunc("/login", app.loginHandler)   // Used to Login as a user.

	mux.Handle("/api/problems", app.APIAuthMiddleware(http.HandlerFunc(app.problemHandler)))
	mux.Handle("/api/problems/{problem_Id}", app.APIAuthMiddleware(http.HandlerFunc(app.problemInfoHandler)))
	mux.Handle("/api/methods", app.APIAuthMiddleware(http.HandlerFunc(app.methodHandler)))
	mux.Handle("/api/methods/{method_Id}", app.APIAuthMiddleware(http.HandlerFunc(app.methodInfoHandler)))
	mux.Handle("/api/llms", app.APIAuthMiddleware(http.HandlerFunc(app.handleLLM)))
	mux.Handle("/api/llms/{llm_Id}", app.APIAuthMiddleware(http.HandlerFunc(app.handleLLM)))
	mux.Handle("/api/experiments", app.APIAuthMiddleware(http.HandlerFunc(app.handleExperiments)))
	mux.Handle("/api/experiments/{experiment_Id}", app.APIAuthMiddleware(http.HandlerFunc(app.handleExperimentwithID)))
	mux.Handle("/api/users/me", app.APIAuthMiddleware(http.HandlerFunc(app.WhoAmI)))
	mux.Handle("/api/users/me/update_api", app.APIAuthMiddleware(http.HandlerFunc(app.UpdateAPI)))

	server := &http.Server{
		Addr:    ":8080",
		Handler: mux,
	}
	fmt.Println("Server listening on :8080")
	if err := server.ListenAndServe(); err != nil &&
		err != http.ErrServerClosed {
		panic(err)
	}
}
