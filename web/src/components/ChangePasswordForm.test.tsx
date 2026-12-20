import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import ChangePasswordForm from "./ChangePasswordForm";
import { api, ApiError } from "@/lib/api";

afterEach(() => vi.restoreAllMocks());

function setup(onDone = vi.fn()) {
  const qc = new QueryClient();
  render(
    <QueryClientProvider client={qc}>
      <ChangePasswordForm onDone={onDone} />
    </QueryClientProvider>,
  );
  return { qc, onDone, user: userEvent.setup() };
}

async function fill(user: ReturnType<typeof userEvent.setup>, cur: string, next: string, confirm: string) {
  await user.type(screen.getByLabelText("Current password"), cur);
  await user.type(screen.getByLabelText("New password"), next);
  await user.type(screen.getByLabelText("Confirm new password"), confirm);
  await user.click(screen.getByRole("button", { name: "Change password" }));
}

test("rejects mismatched confirmation without calling the API", async () => {
  const post = vi.spyOn(api, "post");
  const { user } = setup();
  await fill(user, "password-dev-123", "brand-new-password", "different-password");
  expect(await screen.findByRole("alert")).toHaveTextContent("do not match");
  expect(post).not.toHaveBeenCalled();
});

test("submits and stores the updated user", async () => {
  const post = vi
    .spyOn(api, "post")
    .mockResolvedValue({ id: "u1", username: "admin", must_change_password: false });
  const { qc, onDone, user } = setup();
  await fill(user, "password-dev-123", "brand-new-password", "brand-new-password");
  expect(post).toHaveBeenCalledWith("/auth/change-password", {
    current_password: "password-dev-123",
    new_password: "brand-new-password",
  });
  await vi.waitFor(() => expect(onDone).toHaveBeenCalled());
  expect(qc.getQueryData(["me"])).toMatchObject({ must_change_password: false });
});

test("shows the server error", async () => {
  vi.spyOn(api, "post").mockRejectedValue(new ApiError(422, "invalid_current_password", "current password is incorrect"));
  const { user } = setup();
  await fill(user, "wrong-password", "brand-new-password", "brand-new-password");
  expect(await screen.findByRole("alert")).toHaveTextContent("current password is incorrect");
});
