---
title: Own Pixie cloud with Terraform
nav_order: 9
---

# Own Pixie cloud with Terraform
{: .no_toc }

1. TOC
{:toc}

{: .warning }
Alpha, like the rest of the stack. This page shows the shape of a setup, not a finished module: the snippets are shortened, every name in them is an example, and you have to adapt them to your cluster.

The [install](install.html) page registers Pixie with the public SOC cloud. To keep the cockpit and its logins in your own hands as well, run the Pixie cloud yourself and let it authenticate against an identity provider you host. This page outlines that with Terraform and [Zitadel](https://zitadel.com), an open-source identity provider.

## The layers

Each layer is its own Terraform root with its own state, applied in this order.

| Layer | What it creates | Providers |
|---|---|---|
| 1. Cluster base | An ingress controller, [cert-manager](https://cert-manager.io) with an issuer, and DNS records for the three host names below | `helm`, `kubernetes` |
| 2. Zitadel install | A PostgreSQL database and the Zitadel Helm chart, served at `auth.<domain>` | `helm`, `kubernetes`, `random` |
| 3. Zitadel configuration | An organisation, a project, an OIDC application for the Pixie UI and a first user | [`zitadel/zitadel`](https://registry.terraform.io/providers/zitadel/zitadel/latest/docs) |
| 4. Pixie cloud | The Pixie cloud itself, told to log in through OIDC | see below |

Host names used on this page, for a domain `cloud.example.org`:

| Host | Serves |
|---|---|
| `cloud.example.org`, `work.cloud.example.org` | Pixie cloud (API and UI) |
| `auth.cloud.example.org` | Zitadel |

Layers 2 and 3 cannot be one root. The `zitadel` provider logs in to a running Zitadel with a key that only exists after the chart's first start, so it cannot even plan while layer 2 is still to be applied.

## Layer 2: install Zitadel

The chart comes from `https://charts.zitadel.com`. It expects a PostgreSQL server it can reach with an admin user; its init job creates the `zitadel` database and role itself. Any PostgreSQL works, in the cluster or outside it.

```hcl
resource "helm_release" "zitadel" {
  name       = "zitadel"
  repository = "https://charts.zitadel.com"
  chart      = "zitadel"
  version    = "10.0.6"
  namespace  = "auth"
  timeout    = 900

  values = [yamlencode({
    zitadel = {
      masterkeySecretName = "zitadel-masterkey" # Secret with key 'masterkey', exactly 32 characters

      configmapConfig = {
        ExternalDomain = "auth.cloud.example.org"
        ExternalPort   = 443
        ExternalSecure = true
        TLS            = { Enabled = false } # TLS ends at the ingress

        Database = { Postgres = {
          Host     = "postgres.auth.svc.cluster.local"
          Port     = 5432
          Database = "zitadel"
          User     = { Username = "zitadel",  SSL = { Mode = "disable" } }
          Admin    = { Username = "postgres", SSL = { Mode = "disable" } }
        } }
      }

      # Rendered into a Secret and merged with configmapConfig.
      secretConfig = { Database = { Postgres = {
        User  = { Password = random_password.zitadel_db.result }
        Admin = { Password = random_password.postgres_admin.result }
      } } }
    }

    ingress = {
      enabled   = true
      className = "traefik"
      hosts     = [{ host = "auth.cloud.example.org", paths = [{ path = "/", pathType = "Prefix" }] }]
      tls       = [{ hosts = ["auth.cloud.example.org"], secretName = "zitadel-tls" }]
    }

    login = { ingress = {
      enabled   = true
      className = "traefik"
      hosts     = [{ host = "auth.cloud.example.org", paths = [{ path = "/ui/v2/login", pathType = "Prefix" }] }]
      tls       = [{ hosts = ["auth.cloud.example.org"], secretName = "zitadel-tls" }]
    } }
  })]
}
```

Things to know:

- **Two backends on one host.** Zitadel 4 serves its login pages from a second service. `/ui/v2/login` goes to `zitadel-login` on port 3000 over HTTP/1.1; everything else goes to `zitadel` on port 8080.
- **The main service speaks HTTP/2 without TLS (h2c).** The ingress controller has to use h2c towards it, or the API and the console fail. For Traefik the chart already puts the needed annotation on the Service; other controllers need their own setting.
- **The bootstrap key.** On first start Zitadel creates a machine user, by default `iam-admin`, and the chart's setup job stores its key in a Secret of that name, under `iam-admin.json`, in the release namespace. Layer 3 logs in with it.
- **Self-registration** is on by default. `DefaultInstance.LoginPolicy.AllowRegister = false` in `configmapConfig` turns it off for a new instance; then accounts come from Terraform or from an administrator.

## Layer 3: configure Zitadel

```hcl
provider "zitadel" {
  domain           = "auth.cloud.example.org"
  port             = "443"
  insecure         = false
  jwt_profile_json = data.kubernetes_secret_v1.iam_admin.data["iam-admin.json"]
}

resource "zitadel_org" "pixie" {
  name = "pixie-cloud"
}

resource "zitadel_project" "pixie" {
  org_id = zitadel_org.pixie.id
  name   = "pixie-cloud"
}

resource "zitadel_application_oidc" "pixie_ui" {
  org_id     = zitadel_org.pixie.id
  project_id = zitadel_project.pixie.id
  name       = "pixie-cloud-ui"

  app_type         = "OIDC_APP_TYPE_USER_AGENT"
  auth_method_type = "OIDC_AUTH_METHOD_TYPE_NONE"

  redirect_uris = [
    "https://cloud.example.org/auth/callback",
    "https://work.cloud.example.org/auth/callback",
  ]
  post_logout_redirect_uris = ["https://work.cloud.example.org"]

  response_types    = ["OIDC_RESPONSE_TYPE_CODE", "OIDC_RESPONSE_TYPE_ID_TOKEN_TOKEN"]
  grant_types       = ["OIDC_GRANT_TYPE_AUTHORIZATION_CODE", "OIDC_GRANT_TYPE_IMPLICIT"]
  access_token_type = "OIDC_TOKEN_TYPE_BEARER"

  id_token_userinfo_assertion = true
}

resource "zitadel_human_user" "first" {
  org_id            = zitadel_org.pixie.id
  user_name         = "you@example.org"
  email             = "you@example.org"
  first_name        = "First"
  last_name         = "User"
  is_email_verified = true
  initial_password  = random_password.first_user.result
}
```

Things to know:

- **The Pixie UI is a browser application.** It asks for `token id_token` (the implicit flow), so the application needs the implicit grant and the `ID_TOKEN_TOKEN` response type. A browser application has no client secret.
- **Bearer access tokens.** The Pixie cloud takes the access token from the browser and calls Zitadel's userinfo endpoint with it.
- **Verified e-mail.** The Pixie cloud refuses a login whose userinfo says `email_verified: false`. Without a mail server in Zitadel, create users with `is_email_verified = true`.
- **Keep the initial password out of the logs.** Write it to a secret store from the same root, not to an output.
- **Roles.** The Pixie cloud keeps organisations, admins and data-access roles in its own database. It only takes the identity from Zitadel.

## Layer 4: the Pixie cloud

How to deploy the Pixie cloud is described in the [self-hosted Pixie guide](https://docs.px.dev/installing-pixie/install-guides/self-hosted-pixie/); the manifests are in [`k8s/cloud`](https://github.com/k8sstormcenter/pixie/tree/main/k8s/cloud) of the Pixie fork. Only the login part differs. It reads two objects in the `plc` namespace:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: pl-oauth-config
  namespace: plc
data:
  PL_OAUTH_PROVIDER: oidc
  PL_OIDC_HOST: https://auth.cloud.example.org
  PL_OIDC_METADATA_URL: https://auth.cloud.example.org/.well-known/openid-configuration
  PL_OIDC_CLIENT_ID: "<client ID of the application>"
  PL_OIDC_ADDITIONAL_SCOPES: ""
  PL_OIDC_SOCIAL_CONFIG_LOGIN: '[{"buttonText":"Login with SSO","extraParams":{}}]'
  PL_OIDC_SOCIAL_CONFIG_SIGNUP: '[{"buttonText":"Sign up with SSO","extraParams":{}}]'
  PL_AUTH_URI: ""
  PL_AUTH_CLIENT_ID: ""
  PL_AUTH_EMAIL_PASSWORD_CONN: ""
---
apiVersion: v1
kind: Secret
metadata:
  name: cloud-oidc-secrets
  namespace: plc
stringData:
  oidc-client-id: "<client ID of the application>"
  oidc-client-secret: "<any non-empty text>"
```

Things to know:

- **The client ID goes in both objects.** The proxy that serves the UI reads it from the ConfigMap and does not mount the Secret; the auth server reads it from the Secret.
- **The client secret must not be empty.** The auth server stops at start-up without one, although a browser application has none. Any fixed text will do.
- **Leave the `PL_AUTH_*` keys in, empty.** They belong to the Auth0 login, but the auth server's Deployment reads `PL_AUTH_CLIENT_ID` from this ConfigMap and does not start if the key is missing.
- **The auth server must reach `auth.cloud.example.org` from inside the cluster**, by that name: it calls the discovery and userinfo endpoints at the public address. Where the name resolves to an address pods cannot reach (a private load balancer, a VPN address), point it at the ingress controller's Service in the cluster DNS, for example with a CoreDNS `rewrite name` rule.

In Terraform, take the client ID from layer 3 through its state:

```hcl
data "terraform_remote_state" "zitadel" {
  backend = "azurerm" # or whatever backend holds layer 3's state
  config  = { ... }
}

resource "kubernetes_secret_v1" "cloud_oidc" {
  metadata {
    name      = "cloud-oidc-secrets"
    namespace = "plc"
  }
  data = {
    "oidc-client-id"     = data.terraform_remote_state.zitadel.outputs.pixie_client_id
    "oidc-client-secret" = "public-client-no-secret"
  }
}
```

## Point Pixie at your cloud

Follow the [install](install.html) page with your own address in place of the public one:

```sh
export PX_CLOUD_ADDR=cloud.example.org
px auth login --manual
```

and add `--set cloudAddr=cloud.example.org:443` to the Pixie `helm upgrade --install`.

## Check

```sh
curl -fsS https://auth.cloud.example.org/debug/ready
curl -fsS https://auth.cloud.example.org/.well-known/openid-configuration | head -c 200
kubectl -n plc rollout status deploy/auth-server deploy/cloud-proxy
```

Then open `https://work.cloud.example.org`. The login button leads to Zitadel, and back to the Pixie UI after login. The first user is asked to create an organisation.
