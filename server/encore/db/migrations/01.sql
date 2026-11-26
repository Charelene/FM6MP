-- Schema v1 of a title server: game saves held by the server (the FH3MP server's v10 tables, unchanged) and the answers of transacted LSP
-- calls. Saves: every revision of every container a player's game writes (as Azimuth lays it out: a commit marker plus its blobs), the
-- newest few per container, and each account's current run, the only client that may write its saves.
CREATE TABLE save_runs (
    xuid    BIGINT      PRIMARY KEY,
    run     BIGINT      NOT NULL,                -- grows by one at every BeginRun; uploads must name the current one
    client  TEXT        NOT NULL DEFAULT '',
    started TIMESTAMPTZ NOT NULL
);

CREATE TABLE save_revisions (
    xuid     BIGINT      NOT NULL,
    name     TEXT        NOT NULL,               -- container folder name
    revision BIGINT      NOT NULL,               -- Azimuth's revision number (the folder name, 16 hex digits)
    marker   BYTEA       NOT NULL,               -- the commit marker as written ('' for a deletion)
    deleted  BOOLEAN     NOT NULL DEFAULT false, -- the game deleted the container (a tombstone one above the last revision)
    run      BIGINT      NOT NULL,
    at       TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (xuid, name, revision)
);
CREATE INDEX save_revisions_head ON save_revisions (xuid, name, revision DESC);

CREATE TABLE save_files (
    xuid     BIGINT  NOT NULL,
    name     TEXT    NOT NULL,
    revision BIGINT  NOT NULL,
    file     TEXT    NOT NULL,                   -- blob name inside the revision's data folder
    sha256   BYTEA   NOT NULL,
    data     BYTEA   NOT NULL,
    PRIMARY KEY (xuid, name, revision, file),
    FOREIGN KEY (xuid, name, revision) REFERENCES save_revisions ON DELETE CASCADE
);
CREATE INDEX save_files_hash ON save_files (xuid, name, sha256);

-- Transacted calls: the game writes the call to its transaction log before sending it with X-TransactionId and, when no answer arrived,
-- asks for it again after the next logon with Transaction.Reconcile. The answer frame is kept here so both get the same one.
CREATE TABLE lsp_transactions (
    xuid    BIGINT      NOT NULL,
    id      TEXT        NOT NULL,                -- X-TransactionId as sent (32 hex digits)
    call    TEXT        NOT NULL,                -- e.g. User.RetrieveOnlineCredits
    frame   BYTEA       NOT NULL,                -- the response frame as sent
    at      TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (xuid, id)
);
CREATE INDEX lsp_transactions_at ON lsp_transactions (at);
