import { useEffect, useState } from "react"

import { revalidateCacheTag } from "@lib/data/cookies"
import { completeSignIn } from "@lib/iam"
import { navigate } from "@lib/router"
import LoginTemplate from "@modules/account/templates/login-template"
import ErrorMessage from "@modules/checkout/components/error-message"
import Spinner from "@modules/common/icons/spinner"

/** Where IAM returns the shopper. What went wrong is shown to them. */
const CallbackTemplate = () => {
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    completeSignIn().then(
      async () => {
        await revalidateCacheTag("customers")
        navigate("/account", "replace")
      },
      (e: Error) => setError(e.message)
    )
  }, [])

  if (!error) {
    return (
      <div className="flex items-center justify-center py-24">
        <Spinner size={36} />
      </div>
    )
  }
  return (
    <div className="content-container max-w-5xl mx-auto py-12">
      <div className="px-8">
        <ErrorMessage error={error} data-testid="login-error-message" />
      </div>
      <LoginTemplate />
    </div>
  )
}

export default CallbackTemplate
