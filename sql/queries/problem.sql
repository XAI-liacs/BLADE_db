-- name: CreateProblem :one
INSERT INTO problem (id, name, hash, prompt, evaluator, minimisation, config)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT ON CONSTRAINT unique_problem
DO UPDATE SET
    name = EXCLUDED.name,
    prompt = EXCLUDED.prompt,
    evaluator = EXCLUDED.evaluator,
    minimisation = EXCLUDED.minimisation,
    config = EXCLUDED.config
RETURNING id;

-- name: GetProblems :many
SELECT * FROM problem;

-- name: GetVisibleProblemsforUser :many

SELECT
    p.id,
    p.name,
    COUNT(DISTINCT er.run_id)::INT AS run_count

FROM experiment e

JOIN experiment_run er
    ON er.experiment_id = e.id

JOIN run_descriptor rd
    ON rd.run_id = er.run_id

JOIN problem p
    ON p.id = rd.problem_id

WHERE
    e.is_public = TRUE
    OR EXISTS (
        SELECT 1
        FROM user_experiment ue
        WHERE ue.experiment_id = e.id
          AND ue.user_id = sqlc.arg(user_id)
    )

GROUP BY p.id
ORDER BY
    CASE
        WHEN sqlc.arg(sort_by)::TEXT = 'Name'
        THEN p.name END ASC,
    CASE
        WHEN sqlc.arg(sort_by)::TEXT = 'Top'
        THEN COUNT(DISTINCT er.run_id) END DESC,
    p.id ASC;
;


-- name: GetProblemInfo :one

SELECT
    p.*,
    COALESCE(
        ARRAY_AGG(t.tag::TEXT) FILTER (WHERE t.id IS NOT NULL),
        ARRAY[]::TEXT[]
    )::TEXT[] AS tags

FROM problem p

LEFT JOIN tag_problem tp
    ON p.id = tp.problem_id

LEFT JOIN tag t
    ON tp.tag_id = t.id

WHERE p.id = sqlc.arg(problem_id)

GROUP BY p.id;

-- name: GetProblemMetadata :many
SELECT DISTINCT
    p.id,
    p.name,
    p.hash,
    p.minimisation,
    p.config

FROM experiment e

JOIN experiment_run er
    ON er.experiment_id = e.id

JOIN run_descriptor rd
    ON rd.run_id = er.run_id

JOIN problem p
    ON p.id = rd.problem_id

WHERE
    (
        e.is_public = TRUE
        OR EXISTS (
            SELECT 1
            FROM user_experiment ue
            WHERE ue.experiment_id = e.id
              AND ue.user_id = sqlc.arg(user_id)
        )
    )
    AND (
        sqlc.narg(name_contains)::TEXT IS NULL
        OR p.name ILIKE '%' || sqlc.narg(name_contains)::TEXT || '%'
    )
    AND (
        sqlc.narg(optimisation_direction)::TEXT IS NULL
        OR (
            sqlc.narg(optimisation_direction)::TEXT = 'min'
            AND p.minimisation = TRUE
        )
        OR (
            sqlc.narg(optimisation_direction)::TEXT = 'max'
            AND p.minimisation = FALSE
        )
    )

ORDER BY p.name ASC;


-- name: GetProblemInfoForID :one
SELECT
    p.*,

    ARRAY(
        SELECT t.tag::TEXT
        FROM tag_problem tp
        JOIN tag t ON t.id = tp.tag_id
        WHERE tp.problem_id = p.id
    )::TEXT[] AS tags,

    ARRAY(
        SELECT DISTINCT e.id
        FROM experiment e
        JOIN experiment_run er
            ON er.experiment_id = e.id
        JOIN run_descriptor rd
            ON rd.run_id = er.run_id
        WHERE rd.problem_id = p.id
          AND (
              e.is_public = TRUE
              OR EXISTS (
                  SELECT 1
                  FROM user_experiment ue
                  WHERE ue.experiment_id = e.id
                    AND ue.user_id = $2
              )
          )
    )::UUID[] AS experiment_ids

FROM problem p
WHERE p.id = $1
AND EXISTS (
    SELECT 1
    FROM experiment e
    JOIN experiment_run er
        ON er.experiment_id = e.id
    JOIN run_descriptor rd
        ON rd.run_id = er.run_id
    WHERE rd.problem_id = p.id
      AND (
          e.is_public = TRUE
          OR EXISTS (
              SELECT 1
              FROM user_experiment ue
              WHERE ue.experiment_id = e.id
                AND ue.user_id = $2
          )
      )
);
