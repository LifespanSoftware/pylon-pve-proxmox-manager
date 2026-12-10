import React from 'react'
import ReactDOM from 'react-dom/client'
import App from './App'
import { ToastProvider } from './ui'
import { installErrorReporting, reportError } from './report'
import './styles.css'

installErrorReporting()

/** Shows a way back instead of a blank page, and reports what broke. */
class ErrorBoundary extends React.Component<{ children: React.ReactNode }, { error: Error | null }> {
  state = { error: null as Error | null }
  static getDerivedStateFromError(error: Error) { return { error } }
  componentDidCatch(error: Error) { reportError(error) }
  render() {
    if (!this.state.error) return this.props.children
    return (
      <div style={{ display: 'grid', placeItems: 'center', height: '100%', padding: 16 }}>
        <div className="card" style={{ maxWidth: 480, padding: 20 }}>
          <h2 style={{ marginTop: 0 }}>Something went wrong on this page</h2>
          <p className="small muted">It's been recorded in System → Errors. {this.state.error.message}</p>
          <button className="btn primary" onClick={() => { this.setState({ error: null }); location.hash = '#/dashboard' }}>Back to the Overview</button>
        </div>
      </div>
    )
  }
}

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <ToastProvider>
      <ErrorBoundary>
        <App />
      </ErrorBoundary>
    </ToastProvider>
  </React.StrictMode>,
)
