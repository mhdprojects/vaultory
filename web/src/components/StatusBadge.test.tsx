import { render, screen } from "@testing-library/react";
import { StatusBadge } from "./StatusBadge";

test.each([
  ["succeeded", "Succeeded"],
  ["partial", "Partial"],
  ["interrupted", "Interrupted"],
  ["healthy", "Healthy"],
  ["unhealthy", "Unhealthy"],
  ["", "Unknown"],
])("renders %s as %s", (status, label) => {
  render(<StatusBadge status={status} />);
  expect(screen.getByText(label)).toBeInTheDocument();
});
