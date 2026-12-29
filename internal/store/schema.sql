-- Runs at every start and only adds what is missing. The tables live in their own
-- schema, which Supabase does not expose through its public API. Row level
-- security with no policies is a second lock on the same door.
create schema if not exists tesla_connect;

create table if not exists tesla_connect.accounts (
  uid           text primary key,
  vin           text not null default '',
  car_name      text not null default '',
  vehicles      jsonb not null default '[]',
  host          text not null default '',
  access_token  bytea not null,
  refresh_token bytea not null,
  expires_at    timestamptz not null,
  owner_voice   boolean not null default true,
  signed_out    boolean not null default false,
  demo          boolean not null default false,
  created_at    timestamptz not null default now(),
  updated_at    timestamptz not null default now()
);

-- When the person chose how careful to be about voices. Empty until they do.
alter table tesla_connect.accounts add column if not exists voice_chosen_at timestamptz;
-- Proof that the person agreed to the privacy policy: when, and which version.
alter table tesla_connect.accounts add column if not exists privacy_agreed_at timestamptz;
alter table tesla_connect.accounts add column if not exists privacy_version text not null default '';
alter table tesla_connect.accounts add column if not exists risk_agreed_at timestamptz;

-- The lasting record of who agreed to which policy and when. Rows are only ever
-- added, and they stay when the account is deleted.
create table if not exists tesla_connect.consents (
  id      bigint generated always as identity primary key,
  uid     text not null,
  version text not null,
  at      timestamptz not null default now()
);
alter table tesla_connect.consents enable row level security;

create table if not exists tesla_connect.commands (
  id     bigint generated always as identity primary key,
  uid    text not null references tesla_connect.accounts(uid) on delete cascade,
  action text not null,
  source text not null,
  ok     boolean not null,
  detail text not null default '',
  woke   boolean not null default false,
  ms     integer not null,
  at     timestamptz not null default now()
);
create index if not exists commands_uid_at on tesla_connect.commands (uid, at desc);

create table if not exists tesla_connect.secrets (
  name  text primary key,
  value bytea not null
);

alter table tesla_connect.secrets enable row level security;
alter table tesla_connect.accounts enable row level security;
alter table tesla_connect.commands enable row level security;
