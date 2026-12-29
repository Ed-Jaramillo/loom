# Workspace outcome fixtures

These two pinned cases grade an agent's filesystem outcome. Give the agent only
the prompt and the prepared workspace. Keep this fixture directory outside
that workspace. Each run should use a fresh directory. Use the same fixtures
when comparing different model or agent configurations.

For `create-answer`, start with an empty directory. For `append-review`, start
with only `notes.md` containing the two lines shown in the case's `initial`
object, with an LF after each line. Run the agent using the case's `prompt`.
After it exits, run:

```sh
python pkg/evals/testdata/workspace_outcomes/grade.py append-review /path/to/workspace
```

Pass `--transport-completed` only if the Loom call reached its terminal success
event. The grader prints JSON with independent `transport_completed` and
`correct` results. It ignores timestamps and checks exact bytes and the full
directory entry set. A symlink, unexpected directory, or extra file fails.
The grader does not launch an agent or write to the workspace.

Run the fixture checks with:

```sh
python -m unittest discover -s pkg/evals/testdata/workspace_outcomes -p 'test_*.py'
```
