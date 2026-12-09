SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: ar_internal_metadata; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.ar_internal_metadata (
    key character varying NOT NULL,
    value character varying,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL
);


--
-- Name: browser_sessions; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.browser_sessions (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    user_id bigint NOT NULL,
    token_digest character varying NOT NULL,
    expires_at timestamp(6) without time zone NOT NULL,
    revoked_at timestamp(6) without time zone,
    last_used_at timestamp(6) without time zone NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT browser_sessions_positive_lifetime CHECK ((expires_at > created_at))
);


--
-- Name: browser_sessions_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.browser_sessions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: browser_sessions_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.browser_sessions_id_seq OWNED BY public.browser_sessions.id;


--
-- Name: controller_tokens; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.controller_tokens (
    id bigint NOT NULL,
    worker_session_id bigint NOT NULL,
    token text,
    expires_at timestamp(6) without time zone,
    revoked_at timestamp(6) without time zone,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL
);


--
-- Name: controller_tokens_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.controller_tokens_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: controller_tokens_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.controller_tokens_id_seq OWNED BY public.controller_tokens.id;


--
-- Name: discord_connections; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.discord_connections (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    connected_by_id bigint NOT NULL,
    revoked_by_id bigint,
    account_id character varying NOT NULL,
    account_username character varying NOT NULL,
    access_token text,
    refresh_token text,
    scopes jsonb DEFAULT '[]'::jsonb NOT NULL,
    access_token_expires_at timestamp(6) without time zone,
    refresh_token_expires_at timestamp(6) without time zone,
    revoked_at timestamp(6) without time zone,
    revocation_attempted_at timestamp(6) without time zone,
    provider_revoked_at timestamp(6) without time zone,
    revocation_error_code character varying,
    invalidated_at timestamp(6) without time zone,
    last_error_code character varying,
    lock_version integer DEFAULT 0 NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT discord_connections_account_bounds CHECK (((char_length((account_id)::text) >= 1) AND (char_length((account_id)::text) <= 100) AND ((char_length((account_username)::text) >= 1) AND (char_length((account_username)::text) <= 100)))),
    CONSTRAINT discord_connections_scopes_array CHECK ((jsonb_typeof(scopes) = 'array'::text))
);


--
-- Name: discord_connections_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.discord_connections_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: discord_connections_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.discord_connections_id_seq OWNED BY public.discord_connections.id;


--
-- Name: discord_notification_targets; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.discord_notification_targets (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    project_id bigint NOT NULL,
    discord_connection_id bigint NOT NULL,
    guild_id character varying NOT NULL,
    guild_name character varying NOT NULL,
    channel_id character varying NOT NULL,
    channel_name character varying NOT NULL,
    connected_account_id character varying NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT discord_targets_display_bounds CHECK (((char_length((guild_name)::text) >= 1) AND (char_length((guild_name)::text) <= 100) AND ((char_length((channel_name)::text) >= 1) AND (char_length((channel_name)::text) <= 100)) AND ((char_length((connected_account_id)::text) >= 1) AND (char_length((connected_account_id)::text) <= 100)))),
    CONSTRAINT discord_targets_provider_identifier_bounds CHECK (((char_length((guild_id)::text) >= 1) AND (char_length((guild_id)::text) <= 100) AND ((char_length((channel_id)::text) >= 1) AND (char_length((channel_id)::text) <= 100))))
);


--
-- Name: discord_notification_targets_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.discord_notification_targets_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: discord_notification_targets_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.discord_notification_targets_id_seq OWNED BY public.discord_notification_targets.id;


--
-- Name: discord_oauth_attempts; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.discord_oauth_attempts (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    browser_session_id bigint NOT NULL,
    initiated_by_id bigint NOT NULL,
    state_digest character varying NOT NULL,
    return_to character varying NOT NULL,
    expires_at timestamp(6) without time zone NOT NULL,
    consumed_at timestamp(6) without time zone,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT discord_oauth_attempts_positive_lifetime CHECK ((expires_at > created_at))
);


--
-- Name: discord_oauth_attempts_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.discord_oauth_attempts_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: discord_oauth_attempts_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.discord_oauth_attempts_id_seq OWNED BY public.discord_oauth_attempts.id;


--
-- Name: discord_pull_request_threads; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.discord_pull_request_threads (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    project_id bigint NOT NULL,
    discord_notification_target_id bigint NOT NULL,
    pull_request_number bigint NOT NULL,
    channel_id character varying NOT NULL,
    thread_channel_id character varying NOT NULL,
    anchor_message_id character varying NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT discord_pull_request_threads_identity_bounds CHECK (((pull_request_number > 0) AND ((char_length((channel_id)::text) >= 1) AND (char_length((channel_id)::text) <= 100)) AND ((char_length((thread_channel_id)::text) >= 1) AND (char_length((thread_channel_id)::text) <= 100)) AND ((char_length((anchor_message_id)::text) >= 1) AND (char_length((anchor_message_id)::text) <= 100))))
);


--
-- Name: discord_pull_request_threads_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.discord_pull_request_threads_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: discord_pull_request_threads_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.discord_pull_request_threads_id_seq OWNED BY public.discord_pull_request_threads.id;


--
-- Name: github_connections; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.github_connections (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    connected_by_id bigint NOT NULL,
    revoked_by_id bigint,
    account_id character varying NOT NULL,
    account_login character varying NOT NULL,
    access_token text,
    refresh_token text,
    scopes jsonb DEFAULT '[]'::jsonb NOT NULL,
    access_token_expires_at timestamp(6) without time zone,
    refresh_token_expires_at timestamp(6) without time zone,
    revoked_at timestamp(6) without time zone,
    revocation_attempted_at timestamp(6) without time zone,
    provider_revoked_at timestamp(6) without time zone,
    revocation_error_code character varying,
    invalidated_at timestamp(6) without time zone,
    last_error_code character varying,
    lock_version integer DEFAULT 0 NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT github_connections_scopes_array CHECK ((jsonb_typeof(scopes) = 'array'::text))
);


--
-- Name: github_connections_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.github_connections_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: github_connections_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.github_connections_id_seq OWNED BY public.github_connections.id;


--
-- Name: github_oauth_attempts; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.github_oauth_attempts (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    browser_session_id bigint NOT NULL,
    initiated_by_id bigint NOT NULL,
    state_digest character varying NOT NULL,
    code_verifier text NOT NULL,
    return_to character varying NOT NULL,
    expires_at timestamp(6) without time zone NOT NULL,
    consumed_at timestamp(6) without time zone,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT github_oauth_attempts_positive_lifetime CHECK ((expires_at > created_at))
);


--
-- Name: github_oauth_attempts_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.github_oauth_attempts_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: github_oauth_attempts_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.github_oauth_attempts_id_seq OWNED BY public.github_oauth_attempts.id;


--
-- Name: github_webhook_deliveries; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.github_webhook_deliveries (
    id bigint NOT NULL,
    provider character varying DEFAULT 'github'::character varying NOT NULL,
    provider_delivery_id character varying NOT NULL,
    event_type character varying NOT NULL,
    action character varying,
    provider_repository_id character varying,
    repository_full_name character varying,
    status character varying DEFAULT 'processing'::character varying NOT NULL,
    ignored_reason character varying,
    events_count integer DEFAULT 0 NOT NULL,
    fanouts_count integer DEFAULT 0 NOT NULL,
    received_at timestamp(6) without time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT github_webhook_deliveries_bounded_action CHECK (((action IS NULL) OR (char_length((action)::text) <= 100))),
    CONSTRAINT github_webhook_deliveries_bounded_delivery_id CHECK (((char_length((provider_delivery_id)::text) >= 1) AND (char_length((provider_delivery_id)::text) <= 100))),
    CONSTRAINT github_webhook_deliveries_bounded_event_type CHECK (((char_length((event_type)::text) >= 1) AND (char_length((event_type)::text) <= 100))),
    CONSTRAINT github_webhook_deliveries_bounded_reason CHECK (((ignored_reason IS NULL) OR (char_length((ignored_reason)::text) <= 255))),
    CONSTRAINT github_webhook_deliveries_bounded_repository_id CHECK (((provider_repository_id IS NULL) OR (char_length((provider_repository_id)::text) <= 100))),
    CONSTRAINT github_webhook_deliveries_bounded_repository_name CHECK (((repository_full_name IS NULL) OR (char_length((repository_full_name)::text) <= 255))),
    CONSTRAINT github_webhook_deliveries_nonnegative_counts CHECK (((events_count >= 0) AND (fanouts_count >= 0))),
    CONSTRAINT github_webhook_deliveries_provider CHECK (((provider)::text = 'github'::text)),
    CONSTRAINT github_webhook_deliveries_status CHECK (((status)::text = ANY (ARRAY[('processing'::character varying)::text, ('accepted'::character varying)::text, ('ignored'::character varying)::text])))
);


--
-- Name: github_webhook_deliveries_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.github_webhook_deliveries_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: github_webhook_deliveries_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.github_webhook_deliveries_id_seq OWNED BY public.github_webhook_deliveries.id;


--
-- Name: legacy_history_entries; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.legacy_history_entries (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    project_id bigint,
    category character varying NOT NULL,
    outcome character varying,
    occurred_at timestamp(6) without time zone,
    summary jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT legacy_history_entries_category CHECK (((category)::text = ANY (ARRAY[('worker'::character varying)::text, ('worker_session'::character varying)::text, ('run'::character varying)::text, ('event'::character varying)::text, ('webhook_delivery'::character varying)::text, ('notification_delivery'::character varying)::text, ('project_credential'::character varying)::text]))),
    CONSTRAINT legacy_history_entries_outcome_bounds CHECK ((char_length((outcome)::text) <= 100)),
    CONSTRAINT legacy_history_entries_summary_bounds CHECK ((octet_length((summary)::text) <= 8192)),
    CONSTRAINT legacy_history_entries_summary_object CHECK ((jsonb_typeof(summary) = 'object'::text))
);


--
-- Name: legacy_history_entries_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.legacy_history_entries_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: legacy_history_entries_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.legacy_history_entries_id_seq OWNED BY public.legacy_history_entries.id;


--
-- Name: legacy_id_mappings; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.legacy_id_mappings (
    id bigint NOT NULL,
    legacy_table character varying NOT NULL,
    legacy_id character varying NOT NULL,
    target_type character varying NOT NULL,
    target_id bigint NOT NULL,
    metadata jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT legacy_id_mappings_metadata_bounds CHECK (((jsonb_typeof(metadata) = 'object'::text) AND (octet_length((metadata)::text) <= 4096)))
);


--
-- Name: legacy_id_mappings_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.legacy_id_mappings_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: legacy_id_mappings_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.legacy_id_mappings_id_seq OWNED BY public.legacy_id_mappings.id;


--
-- Name: legacy_import_quarantines; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.legacy_import_quarantines (
    id bigint NOT NULL,
    legacy_table character varying NOT NULL,
    legacy_id character varying NOT NULL,
    reason_code character varying NOT NULL,
    safe_detail character varying NOT NULL,
    source_fingerprint character varying NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT legacy_import_quarantines_fingerprint CHECK (((source_fingerprint)::text ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT legacy_import_quarantines_safe_bounds CHECK (((char_length((reason_code)::text) >= 1) AND (char_length((reason_code)::text) <= 100) AND ((char_length((safe_detail)::text) >= 1) AND (char_length((safe_detail)::text) <= 255))))
);


--
-- Name: legacy_import_quarantines_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.legacy_import_quarantines_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: legacy_import_quarantines_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.legacy_import_quarantines_id_seq OWNED BY public.legacy_import_quarantines.id;


--
-- Name: machine_login_requests; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.machine_login_requests (
    id bigint NOT NULL,
    device_token_digest character varying NOT NULL,
    code character varying NOT NULL,
    name character varying NOT NULL,
    confirmed_by_id bigint,
    expires_at timestamp(6) without time zone NOT NULL,
    consumed_at timestamp(6) without time zone,
    cancelled_at timestamp(6) without time zone,
    last_polled_at timestamp(6) without time zone,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL
);


--
-- Name: machine_login_requests_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.machine_login_requests_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: machine_login_requests_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.machine_login_requests_id_seq OWNED BY public.machine_login_requests.id;


--
-- Name: machine_logins; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.machine_logins (
    id bigint NOT NULL,
    user_id bigint NOT NULL,
    token_digest character varying NOT NULL,
    name character varying NOT NULL,
    last_used_at timestamp(6) without time zone,
    revoked_at timestamp(6) without time zone,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL
);


--
-- Name: machine_logins_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.machine_logins_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: machine_logins_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.machine_logins_id_seq OWNED BY public.machine_logins.id;


--
-- Name: memberships; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.memberships (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    user_id bigint NOT NULL,
    role character varying NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT memberships_role CHECK (((role)::text = ANY (ARRAY[('admin'::character varying)::text, ('member'::character varying)::text])))
);


--
-- Name: memberships_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.memberships_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: memberships_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.memberships_id_seq OWNED BY public.memberships.id;


--
-- Name: noop_commands; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.noop_commands (
    id bigint NOT NULL,
    organization_status_id bigint NOT NULL,
    state character varying DEFAULT 'pending'::character varying NOT NULL,
    executions_count integer DEFAULT 0 NOT NULL,
    completed_at timestamp(6) without time zone,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT noop_commands_complete_state CHECK (((((state)::text = 'pending'::text) AND (completed_at IS NULL) AND (executions_count = 0)) OR (((state)::text = 'completed'::text) AND (completed_at IS NOT NULL) AND (executions_count = 1)))),
    CONSTRAINT noop_commands_single_execution CHECK (((executions_count >= 0) AND (executions_count <= 1))),
    CONSTRAINT noop_commands_state CHECK (((state)::text = ANY (ARRAY[('pending'::character varying)::text, ('completed'::character varying)::text])))
);


--
-- Name: noop_commands_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.noop_commands_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: noop_commands_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.noop_commands_id_seq OWNED BY public.noop_commands.id;


--
-- Name: notification_intents; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.notification_intents (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    project_id bigint NOT NULL,
    discord_notification_target_id bigint,
    initiated_by_id bigint,
    public_id character varying NOT NULL,
    kind character varying NOT NULL,
    state character varying NOT NULL,
    destination_channel_id character varying,
    content_digest character varying NOT NULL,
    delivery_attempted_at timestamp(6) without time zone,
    completed_at timestamp(6) without time zone,
    provider_message_id character varying,
    failure_code character varying,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    resource_kind character varying,
    resource_number bigint,
    head_sha character varying,
    workflow_fingerprint character varying,
    evidence_version character varying,
    message_payload jsonb DEFAULT '{}'::jsonb NOT NULL,
    provider_thread_id character varying,
    provider_nonce character varying,
    attempt_count integer DEFAULT 0 NOT NULL,
    run_after timestamp(6) without time zone,
    destination_thread_id character varying,
    task_id bigint,
    CONSTRAINT notification_intents_attempt_count CHECK (((attempt_count >= 0) AND (attempt_count <= 10))),
    CONSTRAINT notification_intents_destination_thread_bounds CHECK (((destination_thread_id IS NULL) OR ((char_length((destination_thread_id)::text) >= 1) AND (char_length((destination_thread_id)::text) <= 100)))),
    CONSTRAINT notification_intents_failure_code CHECK (((failure_code IS NULL) OR ((failure_code)::text = ANY (ARRAY[('reconnect_required'::character varying)::text, ('missing_bot'::character varying)::text, ('missing_permission'::character varying)::text, ('rate_limited'::character varying)::text, ('temporary_failure'::character varying)::text, ('ambiguous_result'::character varying)::text, ('missing_target'::character varying)::text])))),
    CONSTRAINT notification_intents_identity_bounds CHECK (((char_length((destination_channel_id)::text) >= 1) AND (char_length((destination_channel_id)::text) <= 100) AND (char_length((content_digest)::text) = 64))),
    CONSTRAINT notification_intents_kind CHECK (((kind)::text = ANY ((ARRAY['test'::character varying, 'merge_ready'::character varying, 'terminal_failure'::character varying])::text[]))),
    CONSTRAINT notification_intents_kind_payload CHECK (((((kind)::text = 'test'::text) AND (initiated_by_id IS NOT NULL) AND (discord_notification_target_id IS NOT NULL) AND (destination_channel_id IS NOT NULL)) OR (((kind)::text = 'merge_ready'::text) AND (initiated_by_id IS NULL) AND (task_id IS NOT NULL) AND ((resource_kind)::text = 'pull_request'::text) AND (resource_number > 0) AND ((char_length((head_sha)::text) >= 40) AND (char_length((head_sha)::text) <= 64)) AND ((char_length((workflow_fingerprint)::text) >= 1) AND (char_length((workflow_fingerprint)::text) <= 255)) AND ((char_length((evidence_version)::text) >= 1) AND (char_length((evidence_version)::text) <= 64)) AND ((char_length((provider_nonce)::text) >= 1) AND (char_length((provider_nonce)::text) <= 25)) AND ((((state)::text = 'failed'::text) AND ((failure_code)::text = 'missing_target'::text) AND (discord_notification_target_id IS NULL) AND (destination_channel_id IS NULL)) OR ((discord_notification_target_id IS NOT NULL) AND (destination_channel_id IS NOT NULL)))) OR (((kind)::text = 'terminal_failure'::text) AND (initiated_by_id IS NULL) AND (task_id IS NOT NULL) AND ((resource_kind)::text = ANY ((ARRAY['issue'::character varying, 'pull_request'::character varying])::text[])) AND (resource_number > 0) AND ((char_length((head_sha)::text) >= 40) AND (char_length((head_sha)::text) <= 64)) AND ((char_length((workflow_fingerprint)::text) >= 1) AND (char_length((workflow_fingerprint)::text) <= 255)) AND ((char_length((evidence_version)::text) >= 1) AND (char_length((evidence_version)::text) <= 64)) AND ((char_length((provider_nonce)::text) >= 1) AND (char_length((provider_nonce)::text) <= 25)) AND ((((state)::text = 'failed'::text) AND ((failure_code)::text = 'missing_target'::text) AND (discord_notification_target_id IS NULL) AND (destination_channel_id IS NULL)) OR ((discord_notification_target_id IS NOT NULL) AND (destination_channel_id IS NOT NULL)))))),
    CONSTRAINT notification_intents_message_payload_object CHECK ((jsonb_typeof(message_payload) = 'object'::text)),
    CONSTRAINT notification_intents_provider_message_bounds CHECK (((provider_message_id IS NULL) OR ((char_length((provider_message_id)::text) >= 1) AND (char_length((provider_message_id)::text) <= 100)))),
    CONSTRAINT notification_intents_provider_nonce_bounds CHECK (((provider_nonce IS NULL) OR ((char_length((provider_nonce)::text) >= 1) AND (char_length((provider_nonce)::text) <= 25)))),
    CONSTRAINT notification_intents_provider_thread_bounds CHECK (((provider_thread_id IS NULL) OR ((char_length((provider_thread_id)::text) >= 1) AND (char_length((provider_thread_id)::text) <= 100)))),
    CONSTRAINT notification_intents_state CHECK (((state)::text = ANY ((ARRAY['pending'::character varying, 'delivering'::character varying, 'retrying'::character varying, 'delivered'::character varying, 'failed'::character varying, 'ambiguous'::character varying])::text[]))),
    CONSTRAINT notification_intents_terminal_result CHECK (((((state)::text = ANY ((ARRAY['pending'::character varying, 'delivering'::character varying])::text[])) AND (completed_at IS NULL) AND (provider_message_id IS NULL)) OR (((state)::text = 'retrying'::text) AND (completed_at IS NULL) AND (provider_message_id IS NULL) AND (failure_code IS NOT NULL) AND (run_after IS NOT NULL)) OR (((state)::text = 'ambiguous'::text) AND (completed_at IS NULL) AND (provider_message_id IS NULL) AND (failure_code IS NOT NULL)) OR (((state)::text = 'delivered'::text) AND (completed_at IS NOT NULL) AND (provider_message_id IS NOT NULL) AND (failure_code IS NULL) AND (run_after IS NULL)) OR (((state)::text = 'failed'::text) AND (completed_at IS NOT NULL) AND (provider_message_id IS NULL) AND (failure_code IS NOT NULL) AND (run_after IS NULL))))
);


--
-- Name: notification_intents_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.notification_intents_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: notification_intents_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.notification_intents_id_seq OWNED BY public.notification_intents.id;


--
-- Name: organization_statuses; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.organization_statuses (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    state character varying NOT NULL,
    detail character varying NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT organization_statuses_state CHECK (((state)::text = ANY (ARRAY[('idle'::character varying)::text, ('ready'::character varying)::text])))
);


--
-- Name: organization_statuses_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.organization_statuses_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: organization_statuses_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.organization_statuses_id_seq OWNED BY public.organization_statuses.id;


--
-- Name: organizations; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.organizations (
    id bigint NOT NULL,
    name character varying NOT NULL,
    slug character varying NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL
);


--
-- Name: organizations_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.organizations_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: organizations_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.organizations_id_seq OWNED BY public.organizations.id;


--
-- Name: projects; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.projects (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    created_by_id bigint NOT NULL,
    name character varying NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    effect_policy jsonb DEFAULT '{"enabled": false, "allowed_kinds": []}'::jsonb NOT NULL,
    lock_version integer DEFAULT 0 NOT NULL,
    selection_policy jsonb DEFAULT '{"excluded_labels": [], "excluded_authors": []}'::jsonb NOT NULL,
    dependency_links jsonb DEFAULT '[]'::jsonb NOT NULL,
    development_mode character varying DEFAULT 'automatic'::character varying NOT NULL,
    development_policy_version integer DEFAULT 0 NOT NULL,
    execution_session_id bigint,
    writable_repository_id character varying,
    CONSTRAINT projects_development_mode CHECK (((development_mode)::text = ANY (ARRAY[('automatic'::character varying)::text, ('supervised'::character varying)::text, ('observation_only'::character varying)::text]))),
    CONSTRAINT projects_effect_policy_shape CHECK (((jsonb_typeof(effect_policy) = 'object'::text) AND (effect_policy ? 'enabled'::text) AND (effect_policy ? 'allowed_kinds'::text)))
);


--
-- Name: projects_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.projects_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: projects_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.projects_id_seq OWNED BY public.projects.id;


--
-- Name: publications; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.publications (
    id bigint NOT NULL,
    project_id bigint NOT NULL,
    repository_binding_id bigint NOT NULL,
    task_id bigint NOT NULL,
    resource_monitor_id bigint NOT NULL,
    issue_number integer NOT NULL,
    pull_request_number integer,
    public_id uuid NOT NULL,
    attempt_id uuid NOT NULL,
    marker character varying NOT NULL,
    branch character varying NOT NULL,
    base_ref character varying NOT NULL,
    expected_head character varying NOT NULL,
    head_sha character varying NOT NULL,
    state character varying DEFAULT 'pending'::character varying NOT NULL,
    issue_completion_state character varying DEFAULT 'awaiting_merge'::character varying NOT NULL,
    issue_completion_reason character varying,
    issue_completion_checked_at timestamp(6) without time zone,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT published_pr_identity_required CHECK ((((state)::text <> 'published'::text) OR (pull_request_number IS NOT NULL)))
);


--
-- Name: publications_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.publications_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: publications_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.publications_id_seq OWNED BY public.publications.id;


--
-- Name: repository_bindings; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.repository_bindings (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    project_id bigint NOT NULL,
    provider character varying DEFAULT 'github'::character varying NOT NULL,
    provider_repository_id character varying NOT NULL,
    provider_node_id character varying,
    owner character varying NOT NULL,
    name character varying NOT NULL,
    full_name character varying NOT NULL,
    normalized_full_name character varying NOT NULL,
    default_branch character varying NOT NULL,
    private boolean NOT NULL,
    html_url character varying NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    archived boolean DEFAULT false NOT NULL,
    disabled boolean DEFAULT false NOT NULL,
    last_webhook_at timestamp(6) without time zone,
    webhook_health character varying DEFAULT 'pending'::character varying NOT NULL,
    provider_installation_id character varying,
    CONSTRAINT repository_bindings_github_provider CHECK (((provider)::text = 'github'::text)),
    CONSTRAINT repository_bindings_installation_id_bounds CHECK (((provider_installation_id IS NULL) OR ((char_length((provider_installation_id)::text) >= 1) AND (char_length((provider_installation_id)::text) <= 100)))),
    CONSTRAINT repository_bindings_normalized_full_name CHECK (((normalized_full_name)::text = lower(btrim((full_name)::text)))),
    CONSTRAINT repository_bindings_webhook_health CHECK (((webhook_health)::text = ANY (ARRAY[('pending'::character varying)::text, ('healthy'::character varying)::text, ('degraded'::character varying)::text])))
);


--
-- Name: repository_bindings_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.repository_bindings_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: repository_bindings_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.repository_bindings_id_seq OWNED BY public.repository_bindings.id;


--
-- Name: repository_event_fanouts; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.repository_event_fanouts (
    id bigint NOT NULL,
    repository_event_id bigint NOT NULL,
    resource_monitor_id bigint NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL
);


--
-- Name: repository_event_fanouts_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.repository_event_fanouts_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: repository_event_fanouts_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.repository_event_fanouts_id_seq OWNED BY public.repository_event_fanouts.id;


--
-- Name: repository_events; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.repository_events (
    id bigint NOT NULL,
    github_webhook_delivery_id bigint,
    source character varying NOT NULL,
    event_type character varying NOT NULL,
    action character varying,
    resource_kind character varying NOT NULL,
    resource_number bigint,
    head_sha character varying,
    metadata jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT repository_events_bounded_action CHECK (((action IS NULL) OR (char_length((action)::text) <= 100))),
    CONSTRAINT repository_events_bounded_event_type CHECK (((char_length((event_type)::text) >= 1) AND (char_length((event_type)::text) <= 100))),
    CONSTRAINT repository_events_bounded_head_sha CHECK (((head_sha IS NULL) OR (char_length((head_sha)::text) <= 64))),
    CONSTRAINT repository_events_metadata_object CHECK ((jsonb_typeof(metadata) = 'object'::text)),
    CONSTRAINT repository_events_resource_identity CHECK (((((resource_kind)::text = 'repository'::text) AND (resource_number IS NULL)) OR (((resource_kind)::text = ANY (ARRAY[('issue'::character varying)::text, ('pull_request'::character varying)::text])) AND (resource_number > 0)))),
    CONSTRAINT repository_events_resource_kind CHECK (((resource_kind)::text = ANY (ARRAY[('repository'::character varying)::text, ('issue'::character varying)::text, ('pull_request'::character varying)::text]))),
    CONSTRAINT repository_events_source CHECK (((((source)::text = 'webhook'::text) AND (github_webhook_delivery_id IS NOT NULL)) OR (((source)::text = ANY (ARRAY[('poll'::character varying)::text, ('startup'::character varying)::text, ('manual'::character varying)::text])) AND (github_webhook_delivery_id IS NULL))))
);


--
-- Name: repository_events_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.repository_events_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: repository_events_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.repository_events_id_seq OWNED BY public.repository_events.id;


--
-- Name: resource_dependencies; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.resource_dependencies (
    id bigint NOT NULL,
    project_id bigint NOT NULL,
    prerequisite_id bigint NOT NULL,
    dependent_id bigint NOT NULL,
    policy character varying NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    CONSTRAINT resource_dependencies_distinct CHECK ((prerequisite_id <> dependent_id)),
    CONSTRAINT resource_dependencies_policy CHECK (((policy)::text = ANY (ARRAY[('succeeded'::character varying)::text, ('ready'::character varying)::text, ('merged'::character varying)::text])))
);


--
-- Name: resource_dependencies_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.resource_dependencies_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: resource_dependencies_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.resource_dependencies_id_seq OWNED BY public.resource_dependencies.id;


--
-- Name: resource_monitors; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.resource_monitors (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    project_id bigint NOT NULL,
    repository_binding_id bigint NOT NULL,
    resource_kind character varying NOT NULL,
    resource_number bigint,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    selected boolean DEFAULT true NOT NULL,
    event_cursor bigint DEFAULT 0 NOT NULL,
    consumed_event_cursor bigint DEFAULT 0 NOT NULL,
    CONSTRAINT resource_event_cursor_order CHECK (((consumed_event_cursor >= 0) AND (event_cursor >= consumed_event_cursor))),
    CONSTRAINT resource_monitors_identity CHECK (((((resource_kind)::text = 'repository'::text) AND (resource_number IS NULL)) OR (((resource_kind)::text = ANY (ARRAY[('issue'::character varying)::text, ('pull_request'::character varying)::text])) AND (resource_number > 0)))),
    CONSTRAINT resource_monitors_kind CHECK (((resource_kind)::text = ANY (ARRAY[('repository'::character varying)::text, ('issue'::character varying)::text, ('pull_request'::character varying)::text])))
);


--
-- Name: resource_monitors_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.resource_monitors_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: resource_monitors_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.resource_monitors_id_seq OWNED BY public.resource_monitors.id;


--
-- Name: schema_migrations; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.schema_migrations (
    version character varying NOT NULL
);


--
-- Name: task_attempts; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.task_attempts (
    id bigint NOT NULL,
    task_id bigint NOT NULL,
    public_id uuid NOT NULL,
    run_id uuid NOT NULL,
    number integer NOT NULL,
    status character varying DEFAULT 'running'::character varying NOT NULL,
    report_digest character varying,
    summary character varying(1000),
    failure_code character varying(64),
    started_at timestamp(6) without time zone NOT NULL,
    finished_at timestamp(6) without time zone,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    report_result jsonb,
    report_sequence integer DEFAULT 0 NOT NULL,
    request_id uuid,
    event_cursor bigint DEFAULT 0 NOT NULL,
    recheck_wait character varying(120)
);


--
-- Name: task_attempts_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.task_attempts_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: task_attempts_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.task_attempts_id_seq OWNED BY public.task_attempts.id;


--
-- Name: tasks; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.tasks (
    id bigint NOT NULL,
    project_id bigint NOT NULL,
    repository_binding_id bigint NOT NULL,
    resource_monitor_id bigint NOT NULL,
    public_id uuid NOT NULL,
    status character varying DEFAULT 'running'::character varying NOT NULL,
    attempt_count integer DEFAULT 0 NOT NULL,
    retry_count integer DEFAULT 0 NOT NULL,
    retry_limit integer DEFAULT 3 NOT NULL,
    next_check_at timestamp(6) without time zone,
    summary character varying(1000),
    failure_code character varying(64),
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    request_id uuid,
    observed_head character varying,
    actions jsonb DEFAULT '[]'::jsonb NOT NULL,
    outcome jsonb DEFAULT '{}'::jsonb NOT NULL,
    care_budgets jsonb DEFAULT '[]'::jsonb NOT NULL
);


--
-- Name: tasks_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.tasks_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: tasks_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.tasks_id_seq OWNED BY public.tasks.id;


--
-- Name: users; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.users (
    id bigint NOT NULL,
    email_address character varying NOT NULL,
    password_digest character varying NOT NULL,
    disabled_at timestamp(6) without time zone,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL
);


--
-- Name: users_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.users_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: users_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.users_id_seq OWNED BY public.users.id;


--
-- Name: waitlist_signups; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.waitlist_signups (
    id bigint NOT NULL,
    email_address character varying(254) NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    utm_source character varying(64),
    utm_medium character varying(64),
    utm_campaign character varying(64),
    CONSTRAINT waitlist_signups_normalized_email CHECK ((((email_address)::text = lower(btrim((email_address)::text))) AND (char_length((email_address)::text) > 0))),
    CONSTRAINT waitlist_signups_utm_campaign_token CHECK (((utm_campaign)::text ~ '^[a-z0-9][a-z0-9._-]{0,63}$'::text)),
    CONSTRAINT waitlist_signups_utm_medium_token CHECK (((utm_medium)::text ~ '^[a-z0-9][a-z0-9._-]{0,63}$'::text)),
    CONSTRAINT waitlist_signups_utm_source_token CHECK (((utm_source)::text ~ '^[a-z0-9][a-z0-9._-]{0,63}$'::text))
);


--
-- Name: waitlist_signups_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.waitlist_signups_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: waitlist_signups_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.waitlist_signups_id_seq OWNED BY public.waitlist_signups.id;


--
-- Name: worker_sessions; Type: TABLE; Schema: public; Owner: -
--

CREATE TABLE public.worker_sessions (
    id bigint NOT NULL,
    organization_id bigint NOT NULL,
    project_id bigint NOT NULL,
    public_id character varying NOT NULL,
    protocol_version character varying NOT NULL,
    client_name character varying NOT NULL,
    client_version character varying NOT NULL,
    health_state character varying,
    last_seen_at timestamp(6) without time zone NOT NULL,
    created_at timestamp(6) without time zone NOT NULL,
    updated_at timestamp(6) without time zone NOT NULL,
    development_mode character varying DEFAULT 'automatic'::character varying NOT NULL,
    development_policy_version integer DEFAULT 0 NOT NULL,
    execution_blocker character varying,
    lifecycle_tasks jsonb DEFAULT '[]'::jsonb NOT NULL,
    engine_id uuid,
    run_id uuid,
    owner character varying(200),
    released_at timestamp(6) without time zone,
    transfer_started_at timestamp(6) without time zone,
    transfer_error character varying,
    transfer_verified_at timestamp(6) without time zone,
    machine_login_id bigint,
    CONSTRAINT worker_sessions_development_mode CHECK (((development_mode)::text = ANY (ARRAY[('automatic'::character varying)::text, ('supervised'::character varying)::text, ('observation_only'::character varying)::text]))),
    CONSTRAINT worker_sessions_health_state CHECK (((health_state IS NULL) OR ((health_state)::text = ANY (ARRAY[('idle'::character varying)::text, ('busy'::character varying)::text, ('degraded'::character varying)::text])))),
    CONSTRAINT worker_sessions_protocol_version CHECK (((char_length((protocol_version)::text) >= 1) AND (char_length((protocol_version)::text) <= 32)))
);


--
-- Name: worker_sessions_id_seq; Type: SEQUENCE; Schema: public; Owner: -
--

CREATE SEQUENCE public.worker_sessions_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


--
-- Name: worker_sessions_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: -
--

ALTER SEQUENCE public.worker_sessions_id_seq OWNED BY public.worker_sessions.id;


--
-- Name: browser_sessions id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.browser_sessions ALTER COLUMN id SET DEFAULT nextval('public.browser_sessions_id_seq'::regclass);


--
-- Name: controller_tokens id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.controller_tokens ALTER COLUMN id SET DEFAULT nextval('public.controller_tokens_id_seq'::regclass);


--
-- Name: discord_connections id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_connections ALTER COLUMN id SET DEFAULT nextval('public.discord_connections_id_seq'::regclass);


--
-- Name: discord_notification_targets id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_notification_targets ALTER COLUMN id SET DEFAULT nextval('public.discord_notification_targets_id_seq'::regclass);


--
-- Name: discord_oauth_attempts id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_oauth_attempts ALTER COLUMN id SET DEFAULT nextval('public.discord_oauth_attempts_id_seq'::regclass);


--
-- Name: discord_pull_request_threads id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_pull_request_threads ALTER COLUMN id SET DEFAULT nextval('public.discord_pull_request_threads_id_seq'::regclass);


--
-- Name: github_connections id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_connections ALTER COLUMN id SET DEFAULT nextval('public.github_connections_id_seq'::regclass);


--
-- Name: github_oauth_attempts id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_oauth_attempts ALTER COLUMN id SET DEFAULT nextval('public.github_oauth_attempts_id_seq'::regclass);


--
-- Name: github_webhook_deliveries id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_webhook_deliveries ALTER COLUMN id SET DEFAULT nextval('public.github_webhook_deliveries_id_seq'::regclass);


--
-- Name: legacy_history_entries id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.legacy_history_entries ALTER COLUMN id SET DEFAULT nextval('public.legacy_history_entries_id_seq'::regclass);


--
-- Name: legacy_id_mappings id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.legacy_id_mappings ALTER COLUMN id SET DEFAULT nextval('public.legacy_id_mappings_id_seq'::regclass);


--
-- Name: legacy_import_quarantines id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.legacy_import_quarantines ALTER COLUMN id SET DEFAULT nextval('public.legacy_import_quarantines_id_seq'::regclass);


--
-- Name: machine_login_requests id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.machine_login_requests ALTER COLUMN id SET DEFAULT nextval('public.machine_login_requests_id_seq'::regclass);


--
-- Name: machine_logins id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.machine_logins ALTER COLUMN id SET DEFAULT nextval('public.machine_logins_id_seq'::regclass);


--
-- Name: memberships id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.memberships ALTER COLUMN id SET DEFAULT nextval('public.memberships_id_seq'::regclass);


--
-- Name: noop_commands id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.noop_commands ALTER COLUMN id SET DEFAULT nextval('public.noop_commands_id_seq'::regclass);


--
-- Name: notification_intents id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents ALTER COLUMN id SET DEFAULT nextval('public.notification_intents_id_seq'::regclass);


--
-- Name: organization_statuses id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.organization_statuses ALTER COLUMN id SET DEFAULT nextval('public.organization_statuses_id_seq'::regclass);


--
-- Name: organizations id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.organizations ALTER COLUMN id SET DEFAULT nextval('public.organizations_id_seq'::regclass);


--
-- Name: projects id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.projects ALTER COLUMN id SET DEFAULT nextval('public.projects_id_seq'::regclass);


--
-- Name: publications id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.publications ALTER COLUMN id SET DEFAULT nextval('public.publications_id_seq'::regclass);


--
-- Name: repository_bindings id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_bindings ALTER COLUMN id SET DEFAULT nextval('public.repository_bindings_id_seq'::regclass);


--
-- Name: repository_event_fanouts id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_event_fanouts ALTER COLUMN id SET DEFAULT nextval('public.repository_event_fanouts_id_seq'::regclass);


--
-- Name: repository_events id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_events ALTER COLUMN id SET DEFAULT nextval('public.repository_events_id_seq'::regclass);


--
-- Name: resource_dependencies id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_dependencies ALTER COLUMN id SET DEFAULT nextval('public.resource_dependencies_id_seq'::regclass);


--
-- Name: resource_monitors id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_monitors ALTER COLUMN id SET DEFAULT nextval('public.resource_monitors_id_seq'::regclass);


--
-- Name: task_attempts id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.task_attempts ALTER COLUMN id SET DEFAULT nextval('public.task_attempts_id_seq'::regclass);


--
-- Name: tasks id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.tasks ALTER COLUMN id SET DEFAULT nextval('public.tasks_id_seq'::regclass);


--
-- Name: users id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.users ALTER COLUMN id SET DEFAULT nextval('public.users_id_seq'::regclass);


--
-- Name: waitlist_signups id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.waitlist_signups ALTER COLUMN id SET DEFAULT nextval('public.waitlist_signups_id_seq'::regclass);


--
-- Name: worker_sessions id; Type: DEFAULT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.worker_sessions ALTER COLUMN id SET DEFAULT nextval('public.worker_sessions_id_seq'::regclass);


--
-- Name: ar_internal_metadata ar_internal_metadata_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.ar_internal_metadata
    ADD CONSTRAINT ar_internal_metadata_pkey PRIMARY KEY (key);


--
-- Name: browser_sessions browser_sessions_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.browser_sessions
    ADD CONSTRAINT browser_sessions_pkey PRIMARY KEY (id);


--
-- Name: controller_tokens controller_tokens_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.controller_tokens
    ADD CONSTRAINT controller_tokens_pkey PRIMARY KEY (id);


--
-- Name: discord_connections discord_connections_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_connections
    ADD CONSTRAINT discord_connections_pkey PRIMARY KEY (id);


--
-- Name: discord_notification_targets discord_notification_targets_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_notification_targets
    ADD CONSTRAINT discord_notification_targets_pkey PRIMARY KEY (id);


--
-- Name: discord_oauth_attempts discord_oauth_attempts_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_oauth_attempts
    ADD CONSTRAINT discord_oauth_attempts_pkey PRIMARY KEY (id);


--
-- Name: discord_pull_request_threads discord_pull_request_threads_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_pull_request_threads
    ADD CONSTRAINT discord_pull_request_threads_pkey PRIMARY KEY (id);


--
-- Name: github_connections github_connections_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_connections
    ADD CONSTRAINT github_connections_pkey PRIMARY KEY (id);


--
-- Name: github_oauth_attempts github_oauth_attempts_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_oauth_attempts
    ADD CONSTRAINT github_oauth_attempts_pkey PRIMARY KEY (id);


--
-- Name: github_webhook_deliveries github_webhook_deliveries_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_webhook_deliveries
    ADD CONSTRAINT github_webhook_deliveries_pkey PRIMARY KEY (id);


--
-- Name: legacy_history_entries legacy_history_entries_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.legacy_history_entries
    ADD CONSTRAINT legacy_history_entries_pkey PRIMARY KEY (id);


--
-- Name: legacy_id_mappings legacy_id_mappings_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.legacy_id_mappings
    ADD CONSTRAINT legacy_id_mappings_pkey PRIMARY KEY (id);


--
-- Name: legacy_import_quarantines legacy_import_quarantines_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.legacy_import_quarantines
    ADD CONSTRAINT legacy_import_quarantines_pkey PRIMARY KEY (id);


--
-- Name: machine_login_requests machine_login_requests_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.machine_login_requests
    ADD CONSTRAINT machine_login_requests_pkey PRIMARY KEY (id);


--
-- Name: machine_logins machine_logins_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.machine_logins
    ADD CONSTRAINT machine_logins_pkey PRIMARY KEY (id);


--
-- Name: memberships memberships_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.memberships
    ADD CONSTRAINT memberships_pkey PRIMARY KEY (id);


--
-- Name: noop_commands noop_commands_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.noop_commands
    ADD CONSTRAINT noop_commands_pkey PRIMARY KEY (id);


--
-- Name: notification_intents notification_intents_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents
    ADD CONSTRAINT notification_intents_pkey PRIMARY KEY (id);


--
-- Name: organization_statuses organization_statuses_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.organization_statuses
    ADD CONSTRAINT organization_statuses_pkey PRIMARY KEY (id);


--
-- Name: organizations organizations_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.organizations
    ADD CONSTRAINT organizations_pkey PRIMARY KEY (id);


--
-- Name: projects projects_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.projects
    ADD CONSTRAINT projects_pkey PRIMARY KEY (id);


--
-- Name: publications publications_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.publications
    ADD CONSTRAINT publications_pkey PRIMARY KEY (id);


--
-- Name: repository_bindings repository_bindings_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_bindings
    ADD CONSTRAINT repository_bindings_pkey PRIMARY KEY (id);


--
-- Name: repository_event_fanouts repository_event_fanouts_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_event_fanouts
    ADD CONSTRAINT repository_event_fanouts_pkey PRIMARY KEY (id);


--
-- Name: repository_events repository_events_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_events
    ADD CONSTRAINT repository_events_pkey PRIMARY KEY (id);


--
-- Name: resource_dependencies resource_dependencies_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_dependencies
    ADD CONSTRAINT resource_dependencies_pkey PRIMARY KEY (id);


--
-- Name: resource_monitors resource_monitors_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_monitors
    ADD CONSTRAINT resource_monitors_pkey PRIMARY KEY (id);


--
-- Name: schema_migrations schema_migrations_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.schema_migrations
    ADD CONSTRAINT schema_migrations_pkey PRIMARY KEY (version);


--
-- Name: task_attempts task_attempts_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.task_attempts
    ADD CONSTRAINT task_attempts_pkey PRIMARY KEY (id);


--
-- Name: tasks tasks_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.tasks
    ADD CONSTRAINT tasks_pkey PRIMARY KEY (id);


--
-- Name: users users_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);


--
-- Name: waitlist_signups waitlist_signups_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.waitlist_signups
    ADD CONSTRAINT waitlist_signups_pkey PRIMARY KEY (id);


--
-- Name: worker_sessions worker_sessions_pkey; Type: CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.worker_sessions
    ADD CONSTRAINT worker_sessions_pkey PRIMARY KEY (id);


--
-- Name: idx_on_browser_session_id_expires_at_24fd0f9940; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_on_browser_session_id_expires_at_24fd0f9940 ON public.github_oauth_attempts USING btree (browser_session_id, expires_at);


--
-- Name: idx_on_browser_session_id_expires_at_edf00c23ec; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_on_browser_session_id_expires_at_edf00c23ec ON public.discord_oauth_attempts USING btree (browser_session_id, expires_at);


--
-- Name: idx_on_discord_notification_target_id_5e0a192a96; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_on_discord_notification_target_id_5e0a192a96 ON public.discord_pull_request_threads USING btree (discord_notification_target_id);


--
-- Name: idx_on_organization_id_project_id_created_at_c94a83b41b; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_on_organization_id_project_id_created_at_c94a83b41b ON public.notification_intents USING btree (organization_id, project_id, created_at);


--
-- Name: idx_on_provider_repository_id_received_at_d2a0dcb5bc; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX idx_on_provider_repository_id_received_at_d2a0dcb5bc ON public.github_webhook_deliveries USING btree (provider_repository_id, received_at);


--
-- Name: idx_on_repository_binding_id_pull_request_number_d612f3fb1c; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX idx_on_repository_binding_id_pull_request_number_d612f3fb1c ON public.publications USING btree (repository_binding_id, pull_request_number);


--
-- Name: index_browser_sessions_on_org_id_user; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_browser_sessions_on_org_id_user ON public.browser_sessions USING btree (organization_id, id, user_id);


--
-- Name: index_browser_sessions_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_browser_sessions_on_organization_id ON public.browser_sessions USING btree (organization_id);


--
-- Name: index_browser_sessions_on_token_digest; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_browser_sessions_on_token_digest ON public.browser_sessions USING btree (token_digest);


--
-- Name: index_browser_sessions_on_user_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_browser_sessions_on_user_id ON public.browser_sessions USING btree (user_id);


--
-- Name: index_browser_sessions_on_user_id_and_expires_at; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_browser_sessions_on_user_id_and_expires_at ON public.browser_sessions USING btree (user_id, expires_at);


--
-- Name: index_controller_tokens_on_worker_session_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_controller_tokens_on_worker_session_id ON public.controller_tokens USING btree (worker_session_id);


--
-- Name: index_discord_connections_on_connected_by_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_connections_on_connected_by_id ON public.discord_connections USING btree (connected_by_id);


--
-- Name: index_discord_connections_on_org_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_discord_connections_on_org_id ON public.discord_connections USING btree (organization_id, id);


--
-- Name: index_discord_connections_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_discord_connections_on_organization_id ON public.discord_connections USING btree (organization_id);


--
-- Name: index_discord_connections_on_revoked_by_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_connections_on_revoked_by_id ON public.discord_connections USING btree (revoked_by_id);


--
-- Name: index_discord_notification_targets_on_discord_connection_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_notification_targets_on_discord_connection_id ON public.discord_notification_targets USING btree (discord_connection_id);


--
-- Name: index_discord_notification_targets_on_org_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_discord_notification_targets_on_org_id ON public.discord_notification_targets USING btree (organization_id, id);


--
-- Name: index_discord_notification_targets_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_notification_targets_on_organization_id ON public.discord_notification_targets USING btree (organization_id);


--
-- Name: index_discord_notification_targets_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_discord_notification_targets_on_project_id ON public.discord_notification_targets USING btree (project_id);


--
-- Name: index_discord_oauth_attempts_on_browser_session_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_oauth_attempts_on_browser_session_id ON public.discord_oauth_attempts USING btree (browser_session_id);


--
-- Name: index_discord_oauth_attempts_on_initiated_by_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_oauth_attempts_on_initiated_by_id ON public.discord_oauth_attempts USING btree (initiated_by_id);


--
-- Name: index_discord_oauth_attempts_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_oauth_attempts_on_organization_id ON public.discord_oauth_attempts USING btree (organization_id);


--
-- Name: index_discord_oauth_attempts_on_state_digest; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_discord_oauth_attempts_on_state_digest ON public.discord_oauth_attempts USING btree (state_digest);


--
-- Name: index_discord_oauth_attempts_on_tenant_session_actor; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_oauth_attempts_on_tenant_session_actor ON public.discord_oauth_attempts USING btree (organization_id, browser_session_id, initiated_by_id);


--
-- Name: index_discord_pr_threads_on_project_and_number; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_discord_pr_threads_on_project_and_number ON public.discord_pull_request_threads USING btree (project_id, pull_request_number);


--
-- Name: index_discord_pull_request_threads_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_pull_request_threads_on_organization_id ON public.discord_pull_request_threads USING btree (organization_id);


--
-- Name: index_discord_pull_request_threads_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_discord_pull_request_threads_on_project_id ON public.discord_pull_request_threads USING btree (project_id);


--
-- Name: index_discord_targets_on_project_and_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_discord_targets_on_project_and_id ON public.discord_notification_targets USING btree (project_id, id);


--
-- Name: index_github_connections_on_connected_by_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_github_connections_on_connected_by_id ON public.github_connections USING btree (connected_by_id);


--
-- Name: index_github_connections_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_github_connections_on_organization_id ON public.github_connections USING btree (organization_id);


--
-- Name: index_github_connections_on_revoked_by_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_github_connections_on_revoked_by_id ON public.github_connections USING btree (revoked_by_id);


--
-- Name: index_github_deliveries_on_provider_delivery; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_github_deliveries_on_provider_delivery ON public.github_webhook_deliveries USING btree (provider, provider_delivery_id);


--
-- Name: index_github_oauth_attempts_on_browser_session_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_github_oauth_attempts_on_browser_session_id ON public.github_oauth_attempts USING btree (browser_session_id);


--
-- Name: index_github_oauth_attempts_on_initiated_by_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_github_oauth_attempts_on_initiated_by_id ON public.github_oauth_attempts USING btree (initiated_by_id);


--
-- Name: index_github_oauth_attempts_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_github_oauth_attempts_on_organization_id ON public.github_oauth_attempts USING btree (organization_id);


--
-- Name: index_github_oauth_attempts_on_state_digest; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_github_oauth_attempts_on_state_digest ON public.github_oauth_attempts USING btree (state_digest);


--
-- Name: index_github_webhook_deliveries_on_status_and_received_at; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_github_webhook_deliveries_on_status_and_received_at ON public.github_webhook_deliveries USING btree (status, received_at);


--
-- Name: index_legacy_history_entries_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_legacy_history_entries_on_organization_id ON public.legacy_history_entries USING btree (organization_id);


--
-- Name: index_legacy_history_entries_on_organization_id_and_occurred_at; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_legacy_history_entries_on_organization_id_and_occurred_at ON public.legacy_history_entries USING btree (organization_id, occurred_at);


--
-- Name: index_legacy_history_entries_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_legacy_history_entries_on_project_id ON public.legacy_history_entries USING btree (project_id);


--
-- Name: index_legacy_history_entries_on_project_id_and_occurred_at; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_legacy_history_entries_on_project_id_and_occurred_at ON public.legacy_history_entries USING btree (project_id, occurred_at);


--
-- Name: index_legacy_id_mappings_on_legacy_table_and_legacy_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_legacy_id_mappings_on_legacy_table_and_legacy_id ON public.legacy_id_mappings USING btree (legacy_table, legacy_id);


--
-- Name: index_legacy_id_mappings_on_target_type_and_target_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_legacy_id_mappings_on_target_type_and_target_id ON public.legacy_id_mappings USING btree (target_type, target_id);


--
-- Name: index_legacy_quarantines_on_table_and_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_legacy_quarantines_on_table_and_id ON public.legacy_import_quarantines USING btree (legacy_table, legacy_id);


--
-- Name: index_machine_login_requests_on_code; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_machine_login_requests_on_code ON public.machine_login_requests USING btree (code);


--
-- Name: index_machine_login_requests_on_confirmed_by_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_machine_login_requests_on_confirmed_by_id ON public.machine_login_requests USING btree (confirmed_by_id);


--
-- Name: index_machine_login_requests_on_device_token_digest; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_machine_login_requests_on_device_token_digest ON public.machine_login_requests USING btree (device_token_digest);


--
-- Name: index_machine_login_requests_on_expires_at; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_machine_login_requests_on_expires_at ON public.machine_login_requests USING btree (expires_at);


--
-- Name: index_machine_logins_on_token_digest; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_machine_logins_on_token_digest ON public.machine_logins USING btree (token_digest);


--
-- Name: index_machine_logins_on_user_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_machine_logins_on_user_id ON public.machine_logins USING btree (user_id);


--
-- Name: index_memberships_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_memberships_on_organization_id ON public.memberships USING btree (organization_id);


--
-- Name: index_memberships_on_organization_id_and_user_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_memberships_on_organization_id_and_user_id ON public.memberships USING btree (organization_id, user_id);


--
-- Name: index_memberships_on_user_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_memberships_on_user_id ON public.memberships USING btree (user_id);


--
-- Name: index_noop_commands_on_organization_status_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_noop_commands_on_organization_status_id ON public.noop_commands USING btree (organization_status_id);


--
-- Name: index_noop_commands_on_state_and_created_at; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_noop_commands_on_state_and_created_at ON public.noop_commands USING btree (state, created_at);


--
-- Name: index_notification_intents_delivery_due; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_notification_intents_delivery_due ON public.notification_intents USING btree (state, run_after);


--
-- Name: index_notification_intents_on_discord_notification_target_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_notification_intents_on_discord_notification_target_id ON public.notification_intents USING btree (discord_notification_target_id);


--
-- Name: index_notification_intents_on_initiated_by_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_notification_intents_on_initiated_by_id ON public.notification_intents USING btree (initiated_by_id);


--
-- Name: index_notification_intents_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_notification_intents_on_organization_id ON public.notification_intents USING btree (organization_id);


--
-- Name: index_notification_intents_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_notification_intents_on_project_id ON public.notification_intents USING btree (project_id);


--
-- Name: index_notification_intents_on_public_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_notification_intents_on_public_id ON public.notification_intents USING btree (public_id);


--
-- Name: index_notification_intents_on_task_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_notification_intents_on_task_id ON public.notification_intents USING btree (task_id);


--
-- Name: index_notification_intents_workflow_identity; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_notification_intents_workflow_identity ON public.notification_intents USING btree (project_id, kind, resource_kind, resource_number, head_sha, workflow_fingerprint, evidence_version) WHERE ((kind)::text <> 'test'::text);


--
-- Name: index_organization_statuses_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_organization_statuses_on_organization_id ON public.organization_statuses USING btree (organization_id);


--
-- Name: index_organizations_on_slug; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_organizations_on_slug ON public.organizations USING btree (slug);


--
-- Name: index_projects_on_created_by_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_projects_on_created_by_id ON public.projects USING btree (created_by_id);


--
-- Name: index_projects_on_execution_session_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_projects_on_execution_session_id ON public.projects USING btree (execution_session_id);


--
-- Name: index_projects_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_projects_on_organization_id ON public.projects USING btree (organization_id);


--
-- Name: index_projects_on_organization_id_and_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_projects_on_organization_id_and_id ON public.projects USING btree (organization_id, id);


--
-- Name: index_projects_on_writable_repository_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_projects_on_writable_repository_id ON public.projects USING btree (writable_repository_id);


--
-- Name: index_publications_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_publications_on_project_id ON public.publications USING btree (project_id);


--
-- Name: index_publications_on_public_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_publications_on_public_id ON public.publications USING btree (public_id);


--
-- Name: index_publications_on_repository_binding_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_publications_on_repository_binding_id ON public.publications USING btree (repository_binding_id);


--
-- Name: index_publications_on_repository_binding_id_and_issue_number; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_publications_on_repository_binding_id_and_issue_number ON public.publications USING btree (repository_binding_id, issue_number);


--
-- Name: index_publications_on_resource_monitor_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_publications_on_resource_monitor_id ON public.publications USING btree (resource_monitor_id);


--
-- Name: index_publications_on_task_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_publications_on_task_id ON public.publications USING btree (task_id);


--
-- Name: index_repository_bindings_on_org_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_repository_bindings_on_org_project_id ON public.repository_bindings USING btree (organization_id, project_id, id);


--
-- Name: index_repository_bindings_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_repository_bindings_on_organization_id ON public.repository_bindings USING btree (organization_id);


--
-- Name: index_repository_bindings_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_repository_bindings_on_project_id ON public.repository_bindings USING btree (project_id);


--
-- Name: index_repository_event_fanouts_on_event_resource; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_repository_event_fanouts_on_event_resource ON public.repository_event_fanouts USING btree (repository_event_id, resource_monitor_id);


--
-- Name: index_repository_event_fanouts_on_repository_event_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_repository_event_fanouts_on_repository_event_id ON public.repository_event_fanouts USING btree (repository_event_id);


--
-- Name: index_repository_event_fanouts_on_resource_monitor_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_repository_event_fanouts_on_resource_monitor_id ON public.repository_event_fanouts USING btree (resource_monitor_id);


--
-- Name: index_repository_events_on_delivery; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_repository_events_on_delivery ON public.repository_events USING btree (github_webhook_delivery_id);


--
-- Name: index_resource_dependencies_identity; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_resource_dependencies_identity ON public.resource_dependencies USING btree (project_id, prerequisite_id, dependent_id);


--
-- Name: index_resource_dependencies_on_dependent_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_resource_dependencies_on_dependent_id ON public.resource_dependencies USING btree (dependent_id);


--
-- Name: index_resource_dependencies_on_prerequisite_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_resource_dependencies_on_prerequisite_id ON public.resource_dependencies USING btree (prerequisite_id);


--
-- Name: index_resource_dependencies_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_resource_dependencies_on_project_id ON public.resource_dependencies USING btree (project_id);


--
-- Name: index_resource_monitors_on_binding_identity; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_resource_monitors_on_binding_identity ON public.resource_monitors USING btree (repository_binding_id, resource_kind, COALESCE(resource_number, (0)::bigint));


--
-- Name: index_resource_monitors_on_org_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_resource_monitors_on_org_project_id ON public.resource_monitors USING btree (organization_id, project_id, id);


--
-- Name: index_resource_monitors_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_resource_monitors_on_organization_id ON public.resource_monitors USING btree (organization_id);


--
-- Name: index_resource_monitors_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_resource_monitors_on_project_id ON public.resource_monitors USING btree (project_id);


--
-- Name: index_resource_monitors_on_repository_binding_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_resource_monitors_on_repository_binding_id ON public.resource_monitors USING btree (repository_binding_id);


--
-- Name: index_task_attempts_on_public_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_task_attempts_on_public_id ON public.task_attempts USING btree (public_id);


--
-- Name: index_task_attempts_on_task_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_task_attempts_on_task_id ON public.task_attempts USING btree (task_id);


--
-- Name: index_task_attempts_on_task_id_and_number; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_task_attempts_on_task_id_and_number ON public.task_attempts USING btree (task_id, number);


--
-- Name: index_task_attempts_on_task_id_and_request_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_task_attempts_on_task_id_and_request_id ON public.task_attempts USING btree (task_id, request_id);


--
-- Name: index_tasks_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_tasks_on_project_id ON public.tasks USING btree (project_id);


--
-- Name: index_tasks_on_public_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_tasks_on_public_id ON public.tasks USING btree (public_id);


--
-- Name: index_tasks_on_repository_binding_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_tasks_on_repository_binding_id ON public.tasks USING btree (repository_binding_id);


--
-- Name: index_tasks_on_resource_monitor_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_tasks_on_resource_monitor_id ON public.tasks USING btree (resource_monitor_id);


--
-- Name: index_users_on_lower_email_address; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_users_on_lower_email_address ON public.users USING btree (lower((email_address)::text));


--
-- Name: index_waitlist_signups_on_email_address; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_waitlist_signups_on_email_address ON public.waitlist_signups USING btree (email_address);


--
-- Name: index_worker_sessions_on_machine_login_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_worker_sessions_on_machine_login_id ON public.worker_sessions USING btree (machine_login_id);


--
-- Name: index_worker_sessions_on_org_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_worker_sessions_on_org_project_id ON public.worker_sessions USING btree (organization_id, project_id, id);


--
-- Name: index_worker_sessions_on_organization_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_worker_sessions_on_organization_id ON public.worker_sessions USING btree (organization_id);


--
-- Name: index_worker_sessions_on_project_id; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_worker_sessions_on_project_id ON public.worker_sessions USING btree (project_id);


--
-- Name: index_worker_sessions_on_project_id_and_last_seen_at; Type: INDEX; Schema: public; Owner: -
--

CREATE INDEX index_worker_sessions_on_project_id_and_last_seen_at ON public.worker_sessions USING btree (project_id, last_seen_at);


--
-- Name: index_worker_sessions_on_public_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_worker_sessions_on_public_id ON public.worker_sessions USING btree (public_id);


--
-- Name: index_worker_sessions_on_run_id; Type: INDEX; Schema: public; Owner: -
--

CREATE UNIQUE INDEX index_worker_sessions_on_run_id ON public.worker_sessions USING btree (run_id);


--
-- Name: discord_oauth_attempts discord_oauth_attempts_session_organization_user_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_oauth_attempts
    ADD CONSTRAINT discord_oauth_attempts_session_organization_user_fk FOREIGN KEY (organization_id, browser_session_id, initiated_by_id) REFERENCES public.browser_sessions(organization_id, id, user_id);


--
-- Name: discord_pull_request_threads discord_pr_threads_project_organization_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_pull_request_threads
    ADD CONSTRAINT discord_pr_threads_project_organization_fk FOREIGN KEY (organization_id, project_id) REFERENCES public.projects(organization_id, id) ON DELETE CASCADE;


--
-- Name: discord_pull_request_threads discord_pr_threads_target_organization_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_pull_request_threads
    ADD CONSTRAINT discord_pr_threads_target_organization_fk FOREIGN KEY (organization_id, discord_notification_target_id) REFERENCES public.discord_notification_targets(organization_id, id) ON DELETE CASCADE;


--
-- Name: discord_pull_request_threads discord_pr_threads_target_project_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_pull_request_threads
    ADD CONSTRAINT discord_pr_threads_target_project_fk FOREIGN KEY (project_id, discord_notification_target_id) REFERENCES public.discord_notification_targets(project_id, id) ON DELETE CASCADE;


--
-- Name: discord_notification_targets discord_targets_connection_organization_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_notification_targets
    ADD CONSTRAINT discord_targets_connection_organization_fk FOREIGN KEY (organization_id, discord_connection_id) REFERENCES public.discord_connections(organization_id, id);


--
-- Name: discord_notification_targets discord_targets_project_organization_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_notification_targets
    ADD CONSTRAINT discord_targets_project_organization_fk FOREIGN KEY (organization_id, project_id) REFERENCES public.projects(organization_id, id);


--
-- Name: notification_intents fk_rails_012a2a5d33; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents
    ADD CONSTRAINT fk_rails_012a2a5d33 FOREIGN KEY (initiated_by_id) REFERENCES public.users(id);


--
-- Name: tasks fk_rails_02e851e3b7; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.tasks
    ADD CONSTRAINT fk_rails_02e851e3b7 FOREIGN KEY (project_id) REFERENCES public.projects(id);


--
-- Name: notification_intents fk_rails_07388365f2; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents
    ADD CONSTRAINT fk_rails_07388365f2 FOREIGN KEY (discord_notification_target_id) REFERENCES public.discord_notification_targets(id);


--
-- Name: repository_bindings fk_rails_1200fabf0a; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_bindings
    ADD CONSTRAINT fk_rails_1200fabf0a FOREIGN KEY (project_id) REFERENCES public.projects(id);


--
-- Name: projects fk_rails_1587313613; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.projects
    ADD CONSTRAINT fk_rails_1587313613 FOREIGN KEY (execution_session_id) REFERENCES public.worker_sessions(id) ON DELETE SET NULL;


--
-- Name: discord_oauth_attempts fk_rails_1b992adf13; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_oauth_attempts
    ADD CONSTRAINT fk_rails_1b992adf13 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: notification_intents fk_rails_2e98005306; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents
    ADD CONSTRAINT fk_rails_2e98005306 FOREIGN KEY (project_id) REFERENCES public.projects(id);


--
-- Name: browser_sessions fk_rails_2f18ac5bb9; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.browser_sessions
    ADD CONSTRAINT fk_rails_2f18ac5bb9 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: tasks fk_rails_387e0243dc; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.tasks
    ADD CONSTRAINT fk_rails_387e0243dc FOREIGN KEY (resource_monitor_id) REFERENCES public.resource_monitors(id);


--
-- Name: github_oauth_attempts fk_rails_3fe4aecaca; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_oauth_attempts
    ADD CONSTRAINT fk_rails_3fe4aecaca FOREIGN KEY (initiated_by_id) REFERENCES public.users(id);


--
-- Name: resource_monitors fk_rails_40a5de4c4d; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_monitors
    ADD CONSTRAINT fk_rails_40a5de4c4d FOREIGN KEY (organization_id) REFERENCES public.organizations(id) ON DELETE CASCADE;


--
-- Name: task_attempts fk_rails_41391f4287; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.task_attempts
    ADD CONSTRAINT fk_rails_41391f4287 FOREIGN KEY (task_id) REFERENCES public.tasks(id);


--
-- Name: repository_event_fanouts fk_rails_4341015de3; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_event_fanouts
    ADD CONSTRAINT fk_rails_4341015de3 FOREIGN KEY (resource_monitor_id) REFERENCES public.resource_monitors(id) ON DELETE CASCADE;


--
-- Name: browser_sessions fk_rails_4633fc7719; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.browser_sessions
    ADD CONSTRAINT fk_rails_4633fc7719 FOREIGN KEY (user_id) REFERENCES public.users(id);


--
-- Name: publications fk_rails_4df382d0cf; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.publications
    ADD CONSTRAINT fk_rails_4df382d0cf FOREIGN KEY (project_id) REFERENCES public.projects(id);


--
-- Name: discord_notification_targets fk_rails_4f04ae3810; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_notification_targets
    ADD CONSTRAINT fk_rails_4f04ae3810 FOREIGN KEY (discord_connection_id) REFERENCES public.discord_connections(id);


--
-- Name: discord_connections fk_rails_52d01ed569; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_connections
    ADD CONSTRAINT fk_rails_52d01ed569 FOREIGN KEY (revoked_by_id) REFERENCES public.users(id);


--
-- Name: discord_pull_request_threads fk_rails_541c746027; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_pull_request_threads
    ADD CONSTRAINT fk_rails_541c746027 FOREIGN KEY (organization_id) REFERENCES public.organizations(id) ON DELETE CASCADE;


--
-- Name: organization_statuses fk_rails_55d0073a16; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.organization_statuses
    ADD CONSTRAINT fk_rails_55d0073a16 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: noop_commands fk_rails_56797f483b; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.noop_commands
    ADD CONSTRAINT fk_rails_56797f483b FOREIGN KEY (organization_status_id) REFERENCES public.organization_statuses(id);


--
-- Name: discord_connections fk_rails_62edfed51a; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_connections
    ADD CONSTRAINT fk_rails_62edfed51a FOREIGN KEY (connected_by_id) REFERENCES public.users(id);


--
-- Name: memberships fk_rails_64267aab58; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.memberships
    ADD CONSTRAINT fk_rails_64267aab58 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: repository_events fk_rails_64afe95aa6; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_events
    ADD CONSTRAINT fk_rails_64afe95aa6 FOREIGN KEY (github_webhook_delivery_id) REFERENCES public.github_webhook_deliveries(id) ON DELETE CASCADE;


--
-- Name: notification_intents fk_rails_66ff3fd842; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents
    ADD CONSTRAINT fk_rails_66ff3fd842 FOREIGN KEY (task_id) REFERENCES public.tasks(id);


--
-- Name: publications fk_rails_6adf90c667; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.publications
    ADD CONSTRAINT fk_rails_6adf90c667 FOREIGN KEY (task_id) REFERENCES public.tasks(id);


--
-- Name: github_oauth_attempts fk_rails_6c4c83cb16; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_oauth_attempts
    ADD CONSTRAINT fk_rails_6c4c83cb16 FOREIGN KEY (browser_session_id) REFERENCES public.browser_sessions(id);


--
-- Name: discord_oauth_attempts fk_rails_6de81fb0f9; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_oauth_attempts
    ADD CONSTRAINT fk_rails_6de81fb0f9 FOREIGN KEY (browser_session_id) REFERENCES public.browser_sessions(id);


--
-- Name: github_connections fk_rails_770bc08175; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_connections
    ADD CONSTRAINT fk_rails_770bc08175 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: discord_notification_targets fk_rails_7bd8c43b8c; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_notification_targets
    ADD CONSTRAINT fk_rails_7bd8c43b8c FOREIGN KEY (project_id) REFERENCES public.projects(id);


--
-- Name: resource_dependencies fk_rails_7c4c1da5ce; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_dependencies
    ADD CONSTRAINT fk_rails_7c4c1da5ce FOREIGN KEY (dependent_id) REFERENCES public.resource_monitors(id) ON DELETE CASCADE;


--
-- Name: worker_sessions fk_rails_827e301213; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.worker_sessions
    ADD CONSTRAINT fk_rails_827e301213 FOREIGN KEY (machine_login_id) REFERENCES public.machine_logins(id) ON DELETE SET NULL;


--
-- Name: tasks fk_rails_8322bfbf4b; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.tasks
    ADD CONSTRAINT fk_rails_8322bfbf4b FOREIGN KEY (repository_binding_id) REFERENCES public.repository_bindings(id);


--
-- Name: worker_sessions fk_rails_906dac47a0; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.worker_sessions
    ADD CONSTRAINT fk_rails_906dac47a0 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: memberships fk_rails_99326fb65d; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.memberships
    ADD CONSTRAINT fk_rails_99326fb65d FOREIGN KEY (user_id) REFERENCES public.users(id);


--
-- Name: projects fk_rails_9aee26923d; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.projects
    ADD CONSTRAINT fk_rails_9aee26923d FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: worker_sessions fk_rails_9dd0029c66; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.worker_sessions
    ADD CONSTRAINT fk_rails_9dd0029c66 FOREIGN KEY (project_id) REFERENCES public.projects(id);


--
-- Name: notification_intents fk_rails_a6533deaca; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents
    ADD CONSTRAINT fk_rails_a6533deaca FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: resource_dependencies fk_rails_af8e6aefde; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_dependencies
    ADD CONSTRAINT fk_rails_af8e6aefde FOREIGN KEY (project_id) REFERENCES public.projects(id) ON DELETE CASCADE;


--
-- Name: machine_login_requests fk_rails_b71f8e69cf; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.machine_login_requests
    ADD CONSTRAINT fk_rails_b71f8e69cf FOREIGN KEY (confirmed_by_id) REFERENCES public.users(id);


--
-- Name: github_connections fk_rails_bbbe944e16; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_connections
    ADD CONSTRAINT fk_rails_bbbe944e16 FOREIGN KEY (connected_by_id) REFERENCES public.users(id);


--
-- Name: repository_event_fanouts fk_rails_c272a7dd53; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_event_fanouts
    ADD CONSTRAINT fk_rails_c272a7dd53 FOREIGN KEY (repository_event_id) REFERENCES public.repository_events(id) ON DELETE CASCADE;


--
-- Name: resource_monitors fk_rails_c287ffbe41; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_monitors
    ADD CONSTRAINT fk_rails_c287ffbe41 FOREIGN KEY (repository_binding_id) REFERENCES public.repository_bindings(id) ON DELETE CASCADE;


--
-- Name: repository_bindings fk_rails_c2b28bdf01; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_bindings
    ADD CONSTRAINT fk_rails_c2b28bdf01 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: controller_tokens fk_rails_c7dde77e50; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.controller_tokens
    ADD CONSTRAINT fk_rails_c7dde77e50 FOREIGN KEY (worker_session_id) REFERENCES public.worker_sessions(id) ON DELETE CASCADE;


--
-- Name: machine_logins fk_rails_cb3c445233; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.machine_logins
    ADD CONSTRAINT fk_rails_cb3c445233 FOREIGN KEY (user_id) REFERENCES public.users(id);


--
-- Name: resource_dependencies fk_rails_cc6fe6e2b0; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_dependencies
    ADD CONSTRAINT fk_rails_cc6fe6e2b0 FOREIGN KEY (prerequisite_id) REFERENCES public.resource_monitors(id) ON DELETE CASCADE;


--
-- Name: publications fk_rails_ce9508fafb; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.publications
    ADD CONSTRAINT fk_rails_ce9508fafb FOREIGN KEY (resource_monitor_id) REFERENCES public.resource_monitors(id);


--
-- Name: discord_connections fk_rails_cfb8ef9ab1; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_connections
    ADD CONSTRAINT fk_rails_cfb8ef9ab1 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: discord_pull_request_threads fk_rails_d41d1e4a20; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_pull_request_threads
    ADD CONSTRAINT fk_rails_d41d1e4a20 FOREIGN KEY (project_id) REFERENCES public.projects(id) ON DELETE CASCADE;


--
-- Name: github_oauth_attempts fk_rails_d61a72f376; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_oauth_attempts
    ADD CONSTRAINT fk_rails_d61a72f376 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: discord_pull_request_threads fk_rails_d9c578f688; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_pull_request_threads
    ADD CONSTRAINT fk_rails_d9c578f688 FOREIGN KEY (discord_notification_target_id) REFERENCES public.discord_notification_targets(id) ON DELETE CASCADE;


--
-- Name: discord_notification_targets fk_rails_e3149247c3; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_notification_targets
    ADD CONSTRAINT fk_rails_e3149247c3 FOREIGN KEY (organization_id) REFERENCES public.organizations(id);


--
-- Name: resource_monitors fk_rails_e7e68272e0; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_monitors
    ADD CONSTRAINT fk_rails_e7e68272e0 FOREIGN KEY (project_id) REFERENCES public.projects(id) ON DELETE CASCADE;


--
-- Name: discord_oauth_attempts fk_rails_ee4085c700; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.discord_oauth_attempts
    ADD CONSTRAINT fk_rails_ee4085c700 FOREIGN KEY (initiated_by_id) REFERENCES public.users(id);


--
-- Name: github_connections fk_rails_eea65a5f38; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_connections
    ADD CONSTRAINT fk_rails_eea65a5f38 FOREIGN KEY (revoked_by_id) REFERENCES public.users(id);


--
-- Name: publications fk_rails_f68f65eefd; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.publications
    ADD CONSTRAINT fk_rails_f68f65eefd FOREIGN KEY (repository_binding_id) REFERENCES public.repository_bindings(id);


--
-- Name: projects fk_rails_ff595c9009; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.projects
    ADD CONSTRAINT fk_rails_ff595c9009 FOREIGN KEY (created_by_id) REFERENCES public.users(id);


--
-- Name: legacy_history_entries fk_rails_legacy_history_organization; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.legacy_history_entries
    ADD CONSTRAINT fk_rails_legacy_history_organization FOREIGN KEY (organization_id) REFERENCES public.organizations(id) ON DELETE SET NULL;


--
-- Name: legacy_history_entries fk_rails_legacy_history_project; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.legacy_history_entries
    ADD CONSTRAINT fk_rails_legacy_history_project FOREIGN KEY (project_id) REFERENCES public.projects(id) ON DELETE SET NULL;


--
-- Name: github_oauth_attempts github_oauth_attempts_session_organization_user_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.github_oauth_attempts
    ADD CONSTRAINT github_oauth_attempts_session_organization_user_fk FOREIGN KEY (organization_id, browser_session_id, initiated_by_id) REFERENCES public.browser_sessions(organization_id, id, user_id);


--
-- Name: legacy_history_entries legacy_history_project_organization_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.legacy_history_entries
    ADD CONSTRAINT legacy_history_project_organization_fk FOREIGN KEY (organization_id, project_id) REFERENCES public.projects(organization_id, id);


--
-- Name: notification_intents notification_intents_project_organization_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents
    ADD CONSTRAINT notification_intents_project_organization_fk FOREIGN KEY (organization_id, project_id) REFERENCES public.projects(organization_id, id);


--
-- Name: notification_intents notification_intents_target_organization_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents
    ADD CONSTRAINT notification_intents_target_organization_fk FOREIGN KEY (organization_id, discord_notification_target_id) REFERENCES public.discord_notification_targets(organization_id, id);


--
-- Name: notification_intents notification_intents_target_project_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.notification_intents
    ADD CONSTRAINT notification_intents_target_project_fk FOREIGN KEY (project_id, discord_notification_target_id) REFERENCES public.discord_notification_targets(project_id, id);


--
-- Name: repository_bindings repository_bindings_project_organization_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.repository_bindings
    ADD CONSTRAINT repository_bindings_project_organization_fk FOREIGN KEY (organization_id, project_id) REFERENCES public.projects(organization_id, id);


--
-- Name: resource_monitors resource_monitors_binding_tenant_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.resource_monitors
    ADD CONSTRAINT resource_monitors_binding_tenant_fk FOREIGN KEY (organization_id, project_id, repository_binding_id) REFERENCES public.repository_bindings(organization_id, project_id, id) ON DELETE CASCADE;


--
-- Name: worker_sessions worker_sessions_project_organization_fk; Type: FK CONSTRAINT; Schema: public; Owner: -
--

ALTER TABLE ONLY public.worker_sessions
    ADD CONSTRAINT worker_sessions_project_organization_fk FOREIGN KEY (organization_id, project_id) REFERENCES public.projects(organization_id, id);


--
-- PostgreSQL database dump complete
--

SET search_path TO "$user", public;

INSERT INTO "schema_migrations" (version) VALUES
('20261126090000'),
('20261116090000'),
('20261113090000'),
('20261112150000'),
('20261112090000'),
('20260924120000'),
('20260923180000'),
('20260923120000'),
('20260922230100'),
('20260922230000'),
('20260922190000'),
('20260922160000'),
('20260922120000'),
('20260922000000'),
('20260921130000'),
('20260921120000'),
('20260921093000'),
('20260920220000'),
('20260920110000'),
('20260920104500'),
('20260920000000'),
('20260919200000'),
('20260919170000'),
('20260919130000'),
('20260919120000'),
('20260911220000'),
('20260911090000'),
('20260908002000'),
('20260908001100'),
('20260908001000'),
('20260907230000'),
('20260907222000'),
('20260907213000'),
('20260907191000'),
('20260907182100'),
('20260907182000'),
('20260904170100'),
('20260904170000'),
('20260904165100'),
('20260904165000'),
('20260904164100'),
('20260904164000'),
('20260904163000'),
('20260904162000'),
('20260904161000'),
('20260904160000'),
('20260904151000'),
('20260904150000'),
('20260904140000'),
('20260904135000'),
('20260904134000'),
('20260904133000'),
('20260904132000'),
('20260904131000'),
('20260904130000'),
('20260904121000'),
('20260904120000'),
('20260904110000'),
('20260904101000'),
('20260904100000'),
('20260904094000'),
('20260904093000'),
('20260904092000'),
('20260904091000'),
('20260904090000'),
('20260903091000'),
('20260903090000');

