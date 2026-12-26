import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import Settings from "./Settings";
import { api, ApiError, type AppSettings } from "@/lib/api";

afterEach(() => vi.restoreAllMocks());

const base: AppSettings = {
  staging_retention_days: 7,
  staging_retention_days_default: 7,
  staging_retention_days_min: 1,
  staging_retention_days_max: 36500,
};

function setup(initial: AppSettings = base) {
  const get = vi.spyOn(api, "get").mockResolvedValue(initial);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <Settings />
    </QueryClientProvider>,
  );
  return { get, user: userEvent.setup() };
}

test("shows the current value and the default", async () => {
  setup({ ...base, staging_retention_days: 30 });
  expect(await screen.findByLabelText(/keep local files/i)).toHaveValue(30);
  expect(screen.getByText(/Default: 7/)).toBeInTheDocument();
});

test("saves a new value and confirms it", async () => {
  const { user } = setup();
  const put = vi.spyOn(api, "put").mockResolvedValue({ ...base, staging_retention_days: 14 });
  const input = await screen.findByLabelText(/keep local files/i);
  expect(screen.getByRole("button", { name: "Save" })).toBeDisabled(); // unchanged
  await user.clear(input);
  await user.type(input, "14");
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect(put).toHaveBeenCalledWith("/settings", { staging_retention_days: 14 });
  expect(await screen.findByRole("status")).toHaveTextContent("14 days");
});

test("rejects out-of-range or non-integer values without calling the API", async () => {
  const { user } = setup();
  const put = vi.spyOn(api, "put");
  const input = await screen.findByLabelText(/keep local files/i);
  for (const bad of ["0", "36501", "2.5", ""]) {
    await user.clear(input);
    if (bad) await user.type(input, bad);
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("between 1 and 36500");
  }
  expect(put).not.toHaveBeenCalled();
});

test("shows the server error", async () => {
  const { user } = setup();
  vi.spyOn(api, "put").mockRejectedValue(new ApiError(422, "validation", "staging_retention_days must be a whole number"));
  const input = await screen.findByLabelText(/keep local files/i);
  await user.clear(input);
  await user.type(input, "3");
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("whole number");
});

test("reset to default refills the field but does not save", async () => {
  const { user } = setup({ ...base, staging_retention_days: 30 });
  const put = vi.spyOn(api, "put");
  await user.click(await screen.findByRole("button", { name: "Reset to default" }));
  await waitFor(() => expect(screen.getByLabelText(/keep local files/i)).toHaveValue(7));
  expect(put).not.toHaveBeenCalled();
});
