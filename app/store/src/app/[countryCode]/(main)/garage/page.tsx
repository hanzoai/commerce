import { Metadata } from "next"

import { listVehicles } from "@lib/data/fitment"
import GaragePanel from "@modules/garage/garage-panel"

export const metadata: Metadata = {
  title: "My garage",
  description: "Keep your vehicles here and shop the parts that fit them.",
}

export default async function GaragePage() {
  const result = await listVehicles()
  return (
    <div className="content-container py-12">
      <h1 className="text-2xl-semi mb-8">My garage</h1>
      <GaragePanel
        vehicles={result.ok ? result.vehicles : null}
        unavailable={result.ok ? undefined : result.message}
      />
    </div>
  )
}
