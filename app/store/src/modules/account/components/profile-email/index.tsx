"use client"

import React from "react"
import { ArrowUpRightMini } from "@hanzo/commerce-icons"
import { Button, Text } from "@hanzo/commerce-ui"
import { HttpTypes } from "@hanzo/commerce-types"
import { resolveIamAccountUrl } from "@lib/config-url"

type MyInformationProps = {
  customer: HttpTypes.StoreCustomer
}

const ProfileEmail: React.FC<MyInformationProps> = ({ customer }) => {
  const iamAccountUrl = resolveIamAccountUrl()

  return (
    <div className="w-full text-small-regular" data-testid="account-email-editor">
      <div className="flex flex-col gap-y-3 sm:flex-row sm:items-end sm:justify-between gap-x-4">
        <div className="flex flex-col gap-y-1">
          <span className="uppercase text-ui-fg-base">Email</span>
          <span className="font-semibold text-ui-fg-base" data-testid="current-info">
            {customer.email}
          </span>
          <Text className="text-small-regular text-ui-fg-subtle">
            Managed through Hanzo ID. Update your verified email address in your identity settings.
          </Text>
        </div>
        <div className="shrink-0">
          <Button variant="secondary" className="min-h-[32px] py-1.5" asChild>
            <a
              href={iamAccountUrl}
              target="_blank"
              rel="noopener noreferrer"
              data-testid="manage-email-iam-link"
              className="inline-flex items-center gap-x-1.5"
            >
              <span>Manage in Hanzo ID</span>
              <ArrowUpRightMini />
            </a>
          </Button>
        </div>
      </div>
    </div>
  )
}

export default ProfileEmail
