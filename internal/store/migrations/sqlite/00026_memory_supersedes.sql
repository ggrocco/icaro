-- +goose Up
-- Supersession (ADR 0004): queries leave out a memory that a live memory
-- supersedes, looking its incoming edges up by (project_id, to_ref,
-- kind). With from_id the lookup reads this index alone. It replaces
-- memory_edges_project_to, a prefix of it.
CREATE INDEX memory_edges_to_kind ON memory_edges(project_id, to_ref, kind, from_id);
DROP INDEX memory_edges_project_to;

-- +goose Down
CREATE INDEX memory_edges_project_to ON memory_edges(project_id, to_ref);
DROP INDEX memory_edges_to_kind;
