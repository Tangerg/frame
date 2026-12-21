import { createContext, useContext } from "react";
import { FrameError } from "../errors.js";
import type { Lifetime } from "../lifetime.js";

const Scope = createContext<Lifetime | undefined>(undefined);

export const LifetimeProvider = Scope.Provider;

export function useLifetime(): Lifetime {
  const lifetime = useContext(Scope);
  if (!lifetime) throw new FrameError("invalid", "component is outside its Frame lifetime");
  return lifetime;
}
