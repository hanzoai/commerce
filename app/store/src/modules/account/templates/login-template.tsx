"use client"

import { Button } from "@hanzo/commerce-ui"
import { startSignIn } from "@lib/iam"

const LoginTemplate = () => (
  <div className="w-full flex justify-start px-8 py-8">
    <div
      className="max-w-sm w-full flex flex-col items-center"
      data-testid="login-page"
    >
      <h1 className="text-large-semi uppercase mb-6">Welcome back</h1>
      <p className="text-center text-base-regular text-ui-fg-base mb-8">
        Sign in to access an enhanced shopping experience.
      </p>
      <Button
        size="large"
        className="w-full"
        onClick={() => startSignIn()}
        data-testid="sign-in-button"
      >
        Sign in
      </Button>
      <span className="text-center text-ui-fg-base text-small-regular mt-6">
        Not a member?{" "}
        <button
          type="button"
          onClick={() => startSignIn(true)}
          className="underline"
          data-testid="register-button"
        >
          Join us
        </button>
        .
      </span>
    </div>
  </div>
)

export default LoginTemplate
