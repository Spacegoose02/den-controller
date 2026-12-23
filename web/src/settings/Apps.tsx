import type { Setting } from '../extend'
import { Card } from '../ui'

export const setting: Setting = { order: 60, Component: Apps }

function Apps() {
  return (
    <Card title="Apps">
      <p>Den Controller has an app for Windows, Linux and Android. It opens in a window of its own, and your passkeys work in it.</p>
      <a className="btn" href="https://github.com/Spacegoose02/den-controller/releases/latest" target="_blank" rel="noreferrer">Get the apps</a>
      <p className="m">When the app asks for the controller's address, enter <code>{location.origin}</code>.</p>
    </Card>
  )
}
