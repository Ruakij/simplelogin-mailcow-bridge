SimpleLogin-Mailcow Bridge
--

SimpleLogin API implementation for Bitwarden to generate email aliases in Mailcow

<br>

<!-- TOC -->
- [1. Overview](#1-overview)
  - [1.1. How It Works](#11-how-it-works)
  - [1.2. Features](#12-features)
- [2. Installation](#2-installation)
  - [2.1. Using Docker Compose](#21-using-docker-compose)
    - [2.1.1. Prerequisites](#211-prerequisites)
    - [2.1.2. Setup](#212-setup)
  - [2.2. From Source](#22-from-source)
    - [2.2.1. Prerequisites](#221-prerequisites)
    - [2.2.2. Building](#222-building)
- [3. Configuration](#3-configuration)
  - [3.1. Environment Variables](#31-environment-variables)
  - [3.2. Alias Templates](#32-alias-templates)
    - [3.2.1. Length Control](#321-length-control)
  - [3.3. Failed Login Limit](#33-failed-login-limit)
- [4. Usage](#4-usage)
  - [4.1. Setting up in Mailcow](#41-setting-up-in-mailcow)
  - [4.2. Setting Up in Bitwarden](#42-setting-up-in-bitwarden)
    - [4.2.1. Generating Aliases](#421-generating-aliases)
  - [4.3. Managing Aliases](#43-managing-aliases)
<!-- /TOC -->

<br>

# 1. Overview

This bridge service implements a SimpleLogin-compatible API that allows Bitwarden's email alias generation feature to communicate with a Mailcow email server. Generate random email aliases directly from your Bitwarden vault.

<br>

## 1.1. How It Works

```mermaid
graph TD
    A[Bitwarden Password Vault] -->|Generate Alias| B[SimpleLogin-Mailcow-Bridge]
    B -->|User-Auth SMTP/IMAP| C[Mailcow]
    B -->|Create Alias| C[Mailcow]
```

<br>

## 1.2. Features

- Implements SimpleLogin-compatible API that works with Bitwarden
- Authenticates users with their existing Mailcow credentials
- Creates aliases in Mailcow
- Sophisticated template engine for alias generation with length control
- Support for SMTP and IMAP authentication methods (IMAP by default)
- Configurable authentication caching to improve performance

<br>

# 2. Installation

## 2.1. Using Docker Compose

### 2.1.1. Prerequisites

- A running [Mailcow](https://mailcow.email/) server
- [Docker](https://www.docker.com/) and [Docker Compose](https://docs.docker.com/compose/)
- Mailcow Admin API key

<br>

### 2.1.2. Setup

The image `ghcr.io/ruakij/simplelogin-mailcow-bridge` is published for `linux/amd64` and `linux/arm64` with the tags `latest`, `X.Y.Z`, `X.Y` and `X`.

1. Use `docker-compose.yml` to set up the service:

2. Configure environment variables in docker-compose.yml:

Minimal example:
```yaml
  - MAILCOW_ADMIN_API_URL=https://mail.example.com
  - MAILCOW_ADMIN_API_KEY=your-mailcow-api-key
  - MAILCOW_SERVER_ADDRESS=mail.example.com:993  # For IMAP (default)
  - CORS_ALLOW_ORIGIN=https://your-bitwarden-address  # origin only, without a trailing slash
```

3. Run the service:
```bash
docker-compose up -d
```

<br>

## 2.2. From Source

### 2.2.1. Prerequisites

- Go 1.27 or higher
- Mailcow Admin API key

<br>

### 2.2.2. Building

1. Clone this repository:
```bash
git clone https://git.ruekov.eu/ruakij/simplelogin-mailcow-bridge.git
cd simplelogin-mailcow-bridge
```

2. Build the application:
```bash
go build -o simplelogin-mailcow-bridge
```

3. Set the required environment variables:
```bash
export MAILCOW_ADMIN_API_URL=https://mail.example.com
export MAILCOW_ADMIN_API_KEY=your-mailcow-api-key
export MAILCOW_SERVER_ADDRESS=mail.example.com:993  # For IMAP (default)
export MAILCOW_ALIAS_PUBLIC_COMMENT=simplelogin-mailcow-bridge
```

4. Run the application:
```bash
./simplelogin-mailcow-bridge
```

To run gofmt, vet, tests and lint before each commit:
```bash
git config core.hooksPath .githooks
```

<br>

# 3. Configuration

## 3.1. Environment Variables

The service does not start with an invalid value and names the variable in the error.

Variable | Description | Default
---------|------------|---------
`PORT` | Port to run the service on | 8080
`MAILCOW_ADMIN_API_URL`* | URL of your Mailcow Admin API | -
`MAILCOW_ADMIN_API_KEY`* | Mailcow Admin API key | -
`MAILCOW_AUTH_METHOD` | Method to authenticate users (SMTP or IMAP). With IMAP, the server has to offer `AUTH=PLAIN` | IMAP
`MAILCOW_SERVER_ADDRESS`* | Address to the Mailcow service used for auth (e.g. mail.example.com:993 for IMAP) | -
`MAILCOW_ALIAS_SOGO_VISIBLE` | Create aliases as visible/selectable sender in SOGo (`true`/`false`) | false
`MAILCOW_ALIAS_ALLOW_SEND_AS` | Allow the mailbox to send as the alias address in SOGo and SMTP clients (`true`/`false`) | false
`MAILCOW_ALIAS_PUBLIC_COMMENT` | Public comment set on newly created aliases | simplelogin-mailcow-bridge
`ALIAS_GENERATION_PATTERN` | Pattern for generating aliases | `{firstname}.{lastname}@%d`
`AUTH_CACHE_TTL` | TTL for cached auth entries in seconds (0 to disable) | 300
`CORS_ALLOW_ORIGIN` | CORS Access-Control-Allow-Origin header value | -
`TRUSTED_PROXIES` | Comma separated IP addresses or CIDR ranges of reverse proxies whose `X-Forwarded-For` header names the client, see [Failed Login Limit](#33-failed-login-limit) | -
`LOG_LEVEL` | Log level (DEBUG, INFO, WARN, ERROR) | INFO
`LOG_COLOR` | Enable colored log output (true/false) | true
* Required

<br>

## 3.2. Alias Templates

The bridge supports a sophisticated template engine for generating aliases. You can use the following placeholders in your `ALIAS_GENERATION_PATTERN`:

Pattern | Description | Example Output
--------|------------|---------------
`{word}` | 10 random letters, as no word in the built-in list has 10 | `onfxvqxuby`
`{word:N}` | Built-in word with N letters, N random letters if there is none | `ocean`
`{words}` | Random word or word combination | `brightocean`
`{words:N}` | N random words with separator | `royal.tiger.mountain`
`{word-chars}` | Alphanumeric string starting with a letter | `t5k7bs1q9p`
`{word-chars:N}` | Alphanumeric string of length N | `g8b2p5`
`{chars}` | String with letters, numbers, and special chars | `k4p-r2.n_b1`
`{chars:N}` | String with special chars of length N | `p3j_a8`
`{numbers}` | Random numeric string | `42`
`{numbers:N}` | Numeric string of length N | `27`
`{names}` | Random realistic-looking name | `melito`
`{firstname}` | Random first name | `kevan`
`{lastname}` | Random last name | `tiros`
`{middlename}` | Random middle name | `valen`
`{nickname}` | Random nickname | `niko`
`%d` | Domain from user's email | `example.com`

When using multiple name placeholders without a length, they'll be coordinated to have a similar style.

### 3.2.1. Length Control

You can specify exact lengths or length ranges for most template variables:

Pattern | Description
--------|------------
`{word-chars:8}` | Exactly 8 characters
`{chars:6}` | Exactly 6 characters
`{firstname:5}` | First name of exactly 5 characters
`{firstname:4,8}` | First name between 4-8 characters

Examples with length control:
- `{firstname:4}.{lastname:6}@%d` → `Trev.Nalior@example.com`
- `{word-chars:12}@%d` → `k7bsl5q3p9r2@example.com`
- `{firstname:5,8}_{chars:4}@%d` → `Kevan_b2p6@example.com`

Sensible defaults are applied if values aren't provided:
- Words: 1 word by default
- Word-chars and chars: 10 characters by default
- Names: between 3-10 characters by default

<br>

## 3.3. Failed Login Limit

A login that the mail server rejects counts against the client address and against the account. Within 5 minutes of the first failure, the bridge accepts:

- 10 failures per client address (IPv6: per /64 network)
- 20 failures per account, over all addresses

Beyond that it answers `429 Too Many Requests` with `Retry-After`, without asking the mail server, also for the correct password and for cached logins. A single address cannot lock out an account, several addresses together can. Logins still waiting for the mail server count towards a limit until their outcome is known. When a limit is full that way, further logins wait up to 5 seconds for them and then get a 429 with `Retry-After: 1`. The counters live in memory, are limited to 10000 entries and are reset by a restart.

Behind a reverse proxy every request comes from the proxy's address, so all clients share one limit of 10 failures. Set `TRUSTED_PROXIES` to the address of the proxy as the bridge sees it (with Docker the proxy's container network, not its public address). The bridge then takes the client address from the right-most entry of `X-Forwarded-For` that is not a trusted proxy. The first `X-Forwarded-For` from a peer that is not trusted is logged as a warning. No forwarded header is trusted by default, and `Forwarded` and `X-Real-IP` are never read. Trust only addresses that no client can connect from, as such a client can choose its own address.

<br>

# 4. Usage

## 4.1. Setting up in Mailcow

Depending on your Authentication-method in mailcow, you might have to create an App-password.

1. Log into the mailcow-dashboard (should be your mailcow-domain)
2. **App passwords** > **Create app password**
3. Enter a name for the app password (e.g. `SimpleLogin Bridge`)
4. Set or generate a password
5. Add

## 4.2. Setting Up in Bitwarden

1. In Bitwarden, when creating a new login item, click the **Generate** button in the Username field: Then **Options** > **Type: Forwarded Email address** -> **SimpleLogin**
2. Set
    - **API Key**: Your Mailcow email address and password in the format `<email@domain.com>:<password>`
    - **Self-host server URL**: e.g. `http://your-bridge-address` (without a trailing slash)

<br>

### 4.2.1. Generating Aliases

1. When creating a new login in Bitwarden, click the **Generate** button in the username field
2. Click on the "Generate email" button at the top
3. A new random email alias will be generated and created in Mailcow

<br>

## 4.3. Managing Aliases

All generated aliases can be managed directly in your Mailcow user interface, where you can:
- View all active aliases
- Delete aliases you no longer need
