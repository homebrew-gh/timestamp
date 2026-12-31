import { sdk } from '../sdk'
import { createAdmin, reclaimAccount } from './accounts'
import { chooseAddress } from './address'
import { configureSettings } from './settings'

export const actions = sdk.Actions.of()
  .addAction(createAdmin)
  .addAction(chooseAddress)
  .addAction(configureSettings)
  .addAction(reclaimAccount)
