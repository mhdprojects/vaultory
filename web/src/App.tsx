import { Navigate, Route, Routes } from "react-router-dom";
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
          <Route path="jobs/new" element={<JobWizard />} />
          <Route path="jobs/:id" element={<JobWizard />} />
          <Route path="executions" element={<Executions />} />
          <Route path="executions/:id" element={<ExecutionDetailPage />} />
          <Route path="*" element={<Navigate to="/" replace />} />
        </Route>
      </Route>
    </Routes>
  );
}
