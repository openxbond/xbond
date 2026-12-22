import { cva, type VariantProps } from "class-variance-authority";
import * as React from "react";

import { cn, hasIconChild } from "@/lib/utils";

const alertVariants = cva(
  "relative grid w-full grid-cols-[0_1fr] items-start gap-y-0.5 rounded-card border border-[var(--glass-border)] bg-card/45 px-4 py-3 text-label shadow-[0_10px_28px_-20px_oklch(0.2_0.03_265/25%)] [&>svg]:size-4 [&>svg]:translate-y-0.5 [&>svg]:text-current",
  {
    variants: {
      variant: {
        default: "text-card-foreground",
        destructive:
          "border-destructive/25 bg-destructive/10 text-destructive-text *:data-[slot=alert-description]:text-destructive-text [&>svg]:text-current",
      },
    },
    defaultVariants: {
      variant: "default",
    },
  },
);

function Alert({
  className,
  variant,
  children,
  ...props
}: React.ComponentProps<"div"> & VariantProps<typeof alertVariants>) {
  // 原 has-[>svg] 兩條：直接含 svg 圖標時第一欄讓出圖標寬並加欄距，改渲染
  // 時探測（見 lib/utils 的 hasIconChild）。
  const hasIcon = hasIconChild(children);
  return (
    <div
      data-slot="alert"
      role="alert"
      className={cn(
        alertVariants({ variant }),
        hasIcon && "grid-cols-[calc(var(--spacing)*4)_1fr] gap-x-2.5",
        className,
      )}
      {...props}
    >
      {children}
    </div>
  );
}

function AlertTitle({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="alert-title"
      className={cn(
        "col-start-2 line-clamp-1 min-h-4 font-medium tracking-tight",
        className,
      )}
      {...props}
    />
  );
}

function AlertDescription({
  className,
  ...props
}: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="alert-description"
      className={cn(
        "col-start-2 grid justify-items-start gap-1 text-sm text-muted-foreground [&_p]:leading-relaxed",
        className,
      )}
      {...props}
    />
  );
}

export { Alert, AlertTitle, AlertDescription };
