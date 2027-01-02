/**
 * The shop's admin at the API, signed in through IAM with PKCE as its own
 * application does. The journey uses it for what a shop's staff do, never for
 * what a shopper does.
 */
import { createHash, randomBytes } from "node:crypto"
import { person } from "./accounts.mjs"

export async function staff(cloud, id, { clientId, redirectUri, root = "/v1/commerce" }) {
  const [org] = id.split("/")
  const { name, password } = person(id)
  const verifier = randomBytes(48).toString("base64url")
  const login = await fetch(`${cloud}/v1/iam/login`, {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({
      type: "code", organization: org, username: name, password, clientId, redirectUri, state: "journey",
      scope: "openid profile email", codeChallengeMethod: "S256",
      codeChallenge: createHash("sha256").update(verifier).digest("base64url"),
    }),
  }).then((r) => r.json())
  if (login.status !== "ok") throw new Error(`the shop's admin was not signed in: ${login.msg}`)
  const { access_token } = await fetch(`${cloud}/v1/iam/oauth/token`, {
    method: "POST",
    body: new URLSearchParams({
      grant_type: "authorization_code", client_id: clientId, redirect_uri: redirectUri, code: login.data, code_verifier: verifier,
    }),
  }).then((r) => r.json())
  return (path, body) =>
    fetch(`${cloud}${root}${path}`, {
      method: body ? "POST" : "GET",
      headers: { authorization: `Bearer ${access_token}`, ...(body && { "content-type": "application/json" }) },
      ...(body && { body: JSON.stringify(body) }),
    })
}
