import { createRoot } from 'react-dom/client'
import './themes/fonts.css'
import './themes/themes.css'
import './app.css'
import { App } from './App'
import { applyTheme } from './theme'

applyTheme()
createRoot(document.getElementById('root')!).render(<App />)
