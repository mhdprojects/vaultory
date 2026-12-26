import { Navigate, Route, Routes, useParams } from "react-router-dom";
import RequireAuth from "@/components/RequireAuth";
import Layout from "@/components/Layout";
import AuthPage from "@/pages/AuthPage";
import Dashboard from "@/pages/Dashboard";
import Connections from "@/pages/Connections";
import StorageAccounts from "@/pages/StorageAccounts";
import Jobs from "@/pages/Jobs";
import JobWizard from "@/pages/JobWizard";
import Executions from "@/pages/Executions";
import ExecutionDetailPage from "@/pages/ExecutionDetail";
import Settings from "@/pages/Settings";

// Key the wizard by job id so /jobs/new -> /jobs/:id (or one job to another) starts from a fresh instance
// instead of reusing seeded state from the previous route.
function JobWizardRoute() {
  const { id } = useParams();
  return <JobWizard key={id ?? "new"} />;
}

export default function App() {
  return (
    <Routes>
      <Route path="/login" element={<AuthPage />} />
      <Route element={<RequireAuth />}>
        <Route element={<Layout />}>
          <Route index element={<Dashboard />} />
          <Route path="connections" element={<Connections />} />
          <Route path="storage" element={<StorageAccounts />} />
          {/* Google Drive OAuth callback redirects to /?gdrive=...#/storage-accounts
              (internal/api/handlers_accounts.go); the query string is outside the hash, so it survives this redirect. */}
          <Route path="storage-accounts" element={<Navigate to="/storage" replace />} />
          <Route path="jobs" element={<Jobs />} />
          <Route path="jobs/new" element={<JobWizardRoute />} />
          <Route path="jobs/:id" element={<JobWizardRoute />} />
          <Route path="executions" element={<Executions />} />
          <Route path="executions/:id" element={<ExecutionDetailPage />} />
          <Route path="settings" element={<Settings />} />
          <Route path="*" element={<Navigate to="/" replace />} />
        </Route>
      </Route>
    </Routes>
  );
}
