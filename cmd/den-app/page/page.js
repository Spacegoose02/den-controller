const $ = s => document.querySelector(s)
const address = $('#address'), note = $('#note'), go = $('#go'), anyway = $('#anyway')

function say(text, plain) {
  note.hidden = !text
  note.classList.toggle('plain', !!plain)
  $('#note span').textContent = text ? text[0].toUpperCase() + text.slice(1) + (/[.!?…]$/.test(text) ? '' : '.') : ''
}

async function connect(force) {
  go.disabled = anyway.disabled = true
  anyway.hidden = true
  say('Checking…', true)
  try {
    const res = await fetch('connect', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ address: address.value, anyway: force }) })
    const r = await res.json()
    if (r.state === 'ok') {
      say('Den Controller is open. You can close this window.', true)
      // The other window should be up first: closing the last one ends the browser.
      setTimeout(() => window.close(), 1000)
    } else {
      say(r.message, r.state === 'tab')
      anyway.hidden = r.state === 'error' || r.state === 'tab'
    }
  } catch {
    say('This window lost its connection to the app. Close it and open Den Controller again.')
  }
  go.disabled = anyway.disabled = false
}

$('form').addEventListener('submit', e => { e.preventDefault(); void connect(false) })
anyway.addEventListener('click', () => void connect(true))
address.addEventListener('input', () => { anyway.hidden = true })

fetch('state').then(r => r.json()).then(s => {
  if (s.address) address.value = s.address
  if (s.state === 'offline') go.textContent = 'Try again'
  say(s.message)
  document.querySelector('footer').textContent = 'App version ' + s.version
})
// Stays open for as long as this window does.
void fetch('alive').then(r => r.text()).catch(() => {})
