import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { setNonce } from 'get-nonce'
import { App } from './App'
import { applyTheme, storedTheme } from './theme'
import './index.css'

// Radix adds a <style> element to lock scrolling under dialogs and menus;
// the server's CSP allows it only with this page's nonce.
const nonce = document.querySelector<HTMLMetaElement>('meta[name="csp-nonce"]')?.content
if (nonce && nonce !== '__CSP_NONCE__') setNonce(nonce)

// Set the theme before the first render so the page never flashes light.
applyTheme(storedTheme())

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
