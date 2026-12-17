export function App() {
  return (
    <main className="app-shell">
      <header className="app-header">
        <h1>gdtm — Google Drive Transfer Manager</h1>
        <span className="status-badge">Bootstrap</span>
      </header>
      <section className="app-body">
        <p>
          Desktop application shell initialized. OAuth, persistence, and transfer
          engines are not yet configured in this bootstrap build.
        </p>
      </section>
    </main>
  );
}

export default App;
