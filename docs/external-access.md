# External credentials for embedded Skot

Use `app.Config.AccessSource` when a service manages logins for a trusted Skot
application. The service can run `provider.OpenAccessResolver` without opening a
session. It reads API keys and refreshes ChatGPT logins. Only the access token
and the account information needed for requests go to the application.

## Connect an application

This example runs both sides in one Go process. It uses the owner's saved
logins even if the process has API keys in its environment.

```go
import (
    "context"

    "github.com/levmv/skot/app"
    "github.com/levmv/skot/provider"
)

func run(ctx context.Context, ownerHome, workerHome, root, prompt string) (string, error) {
    store, err := provider.OpenCredentials(ownerHome)
    if err != nil {
        return "", err
    }
    resolver, err := provider.OpenAccessResolver(provider.AccessConfig{
        Home: ownerHome, Credentials: store,
    })
    if err != nil {
        return "", err
    }
    defer resolver.Close()

    application, err := app.Open(ctx, app.Config{
        Home: workerHome, Root: root, ModelURI: "deepseek/deepseek-flash",
        AccessSource: resolver.ResolveAccess,
    })
    if err != nil {
        return "", err
    }
    defer application.Close()
    result, err := application.Run(ctx, prompt, nil)
    return result.Answer, err
}
```

Share a resolver across applications using the same accounts. Use a separate
resolver for each account of the same provider. Choose how the owner finds
credentials and configuration.

| `AccessConfig` | Owner behavior |
| --- | --- |
| No `Credentials` | Use `Home` or `~/.skot`. A nonempty provider environment key takes precedence over a saved key. |
| `Credentials` and `Home` | Use only the supplied store for logins. Read settings and provider definitions from `Home`. |
| `Credentials` with empty `Home` | Use only the supplied store, built-in catalog and explicit settings. |

Pass the result of `provider.OpenCredentials` directly to the resolver to detect
broken profile references. If you wrap the store, a broken reference can look
like a missing login and Skot can cache that answer. For request metrics, wrap
`resolver.ResolveAccess` instead.

For a custom provider, configure the same name on both sides. The owner needs
the provider definition, including `base_url` and `api`, and can omit the list
of models. Each side uses its own network settings.

## Connect separate processes

Implement `provider.AccessSource` as a concurrent, cancellable RPC client.
Make sure a cancelled call returns promptly, including on disconnect. Skot
allows one outstanding call per provider per application. After the two-minute
timeout, requests for that provider fail until the call returns.

On the owner, authenticate the caller, select its resolver and authorize the
exact provider name in each `AccessRequest` before calling `ResolveAccess`.
Send a successful reply with `Access.MarshalBinary` and decode it once with
`Access.UnmarshalBinary`. Keep errors and diagnostic details on the owner and
return a generic error to the application.

Protect the channel and keep both sides' endpoint and proxy settings outside
the agent's control. The encoded reply contains usable credentials and a
relative token lifetime. Never log, store or replay it. Revoking permission
on the owner does not revoke a key or token already issued. If the executor
cannot be trusted with credentials, proxy the provider requests instead.

## Changes and failures

- The application keeps its own settings, catalog and sessions. With an
  external source it skips local logins and environment keys, and disables
  login and logout. The source also supplies web service keys.
- Model requests, compaction and child agents share the application's in-memory
  cache. Clearing or resuming a session keeps it. To apply a changed API key,
  account or permission, close the application and reopen the saved session.
  Closing cancels active child runs.
- Return `provider.NoAccess(name)` when the owner confirms the credential is
  absent. Skot caches this answer until the application is reopened. Services
  such as Keenable that support anonymous use may still send a request.
  Return an error for a denial or a failed lookup. Skot skips that service
  and can try the next web service. Direct page fetching needs no key.
- ChatGPT access refreshes on demand. A failed refresh stops the operation.
  The next operation asks again. A provider HTTP 401 does not force token
  rotation. To replace a revoked token immediately, renew the login on the
  owner and reopen the application.
