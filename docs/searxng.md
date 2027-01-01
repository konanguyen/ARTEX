# Web search through your own SearXNG instance

ARTEX can send `web_search` queries to a [SearXNG](https://github.com/searxng/searxng)
instance you run, in place of DuckDuckGo or a paid search API. Agents keep the
same `web_search` tool with the same input and output; only where the search
goes changes. The per-agent web search switch and the approval rules for
`web_search` apply as before.

ARTEX does not ship or start SearXNG. You run the instance; ARTEX is given its
address.

## What goes where

- ARTEX sends each query to your instance, from the server process, with one
  `GET <base URL>/search?q=<query>&format=json`.
- Your instance sends the query on to the search engines it is configured with,
  from its own network address. What those engines see, and through which
  proxy, is decided by the instance's configuration and not by ARTEX.
- The request to the instance is direct. The separate outbound proxy for web
  search and any proxy in the environment are not used for it, since a local
  instance is normally not reachable through an egress proxy.
- Redirects from the instance are not followed, and a response is read up to
  4 MiB.

Search queries can contain names from the engagement. A self-hosted instance
keeps them off a third-party API account, but the engines behind it still
receive them.

## Preparing the instance

SearXNG answers `format=json` only when the JSON format is enabled. In the
instance's `settings.yml`:

```yaml
search:
  formats:
    - html
    - json
```

Restart the instance after the change. Without it the instance answers
`403 Forbidden`, and the test button in ARTEX says so.

If the instance's rate limiter is on, it can refuse requests from ARTEX with
`429`. Turn the limiter off for a private instance, or exempt the address ARTEX
connects from.

## Configuring ARTEX

In the console: **System → Settings → Web search**.

1. Turn web search on.
2. Choose **SearXNG (self-hosted, no key)** as the provider.
3. Enter the base URL of the instance, for example `http://searxng:8080`, and
   save it. A pasted `/search` endpoint is reduced to the base URL.
4. Use **Test search**. It runs one search for `test` and reports the number of
   results or the instance's error.
5. Turn web search on for each agent that should have it.

The search tool stays off for every agent until a URL is saved.

The URL must start with `http://` or `https://`. It may name a loopback or
private address. It must not contain a user name, a password, a query or a
fragment: the value is a plain setting that the console reads back.

Over the API the setting is `searxng_url` on `PUT /api/settings`, with
`web_search_backend` set to `searxng`.

## Reaching the instance from the ARTEX container

Inside Docker, `127.0.0.1` is the ARTEX container itself, not the host.

- **SearXNG as a container on the same Compose network.** Add it to the Compose
  project, or attach both containers to one network, and use the service name:
  `http://searxng:8080`.
- **SearXNG on the Docker host.** Give the ARTEX service a name for the host
  and use it in the URL, for example `http://host.docker.internal:8888`:

  ```yaml
  services:
    artex:
      extra_hosts:
        - "host.docker.internal:host-gateway"
  ```

  The instance must listen on an address the container can reach, not only on
  the host's `127.0.0.1`.

The bare binary runs on the host, so `http://127.0.0.1:<port>` works there.

## Limits

- One page of results per search, at most 20, as with the other providers.
- Only web links (`http` and `https`) are returned; other result types an
  instance can produce are left out.
- An instance behind HTTP authentication is not supported.
- An `https` instance needs a certificate the ARTEX host already trusts.
- When no engine answers, the tool returns an error that names the engines the
  instance reported as unresponsive.
