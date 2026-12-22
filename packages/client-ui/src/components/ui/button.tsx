import { cva, type VariantProps } from "class-variance-authority";
import { Slot } from "radix-ui";
import * as React from "react";

import { cn, hasIconChild } from "@/lib/utils";

const buttonVariants = cva(
  "inline-flex shrink-0 items-center justify-center gap-1.5 rounded-control text-sm leading-tight font-medium whitespace-nowrap optical-center transition-[background-color,border-color,color,transform] duration-[160ms] ease-[var(--ease-out-expo)] outline-none focus-visible:outline-2 focus-visible:outline-offset-3 focus-visible:outline-ring active:scale-[0.98] active:transition-none disabled:pointer-events-none disabled:opacity-45 aria-invalid:border-destructive aria-invalid:ring-destructive/20 motion-reduce:transition-none max-md:min-h-11 [&_svg]:pointer-events-none [&_svg]:shrink-0 [&_svg:not([class*='size-'])]:size-4",
  {
    variants: {
      variant: {
        destructive:
          "bg-destructive text-destructive-foreground shadow-[0_6px_16px_-10px_oklch(0.57_0.2_25/55%)] hover:bg-destructive/90 active:bg-destructive/80 focus-visible:ring-destructive/20",
        outline:
          "glass-button text-foreground hover:border-control-border hover:bg-inset active:bg-muted",
        secondary:
          "glass-button text-secondary-foreground hover:border-control-border hover:bg-inset active:bg-muted",
        brand:
          "gradient-brand rounded-full bg-brand-action text-brand-action-foreground shadow-brand-action hover:bg-brand-action-hover hover:bg-none active:bg-brand-action-active active:bg-none",
        success:
          "bg-success text-success-foreground shadow-[0_6px_16px_-10px_oklch(0.66_0.14_168/50%)] hover:bg-success/90 active:bg-success/80",
        warning:
          "bg-warning text-warning-foreground hover:bg-warning/90 active:bg-warning/80",
        ghost:
          "text-muted-foreground hover:bg-white/55 hover:text-foreground dark:hover:bg-white/10 active:bg-white/70 dark:active:bg-white/15",
        link: "text-brand-text underline-offset-4 hover:underline active:opacity-70",
      },
      size: {
        default: "h-10 px-3.5 py-1.5 xl:h-11",
        xs: "h-6 gap-1 rounded-[6px] px-2 text-caption [&_svg:not([class*='size-'])]:size-3",
        sm: "h-7 gap-1.5 rounded-[8px] px-2.5 text-xs",
        lg: "h-11 px-[18px] xl:h-12",
        icon: "size-[34px] max-md:size-11",
        "icon-xs": "size-6 rounded-[6px] [&_svg:not([class*='size-'])]:size-3",
        "icon-sm": "size-7 rounded-[8px] max-md:size-11",
        "icon-lg": "size-10",
      },
    },
    defaultVariants: {
      variant: "brand",
      size: "default",
    },
  },
);

// 原 has-[>svg] 的收窄內距：按鈕直接含 svg 圖標時左右各收 2px，改渲染時
// 探測（見 lib/utils 的 hasIconChild）。asChild 時內容在被 slot 的元素裡，
// 探測多下探一層。
const iconPadding: Partial<
  Record<NonNullable<VariantProps<typeof buttonVariants>["size"]>, string>
> = {
  default: "px-3",
  xs: "px-1.5",
  sm: "px-2",
  lg: "px-4",
};

function Button({
  className,
  variant = "brand",
  size = "default",
  asChild = false,
  children,
  ...props
}: React.ComponentProps<"button"> &
  VariantProps<typeof buttonVariants> & {
    asChild?: boolean;
  }) {
  const Comp = asChild ? Slot.Root : "button";
  const iconSource =
    asChild && React.isValidElement(children)
      ? (children.props as { children?: React.ReactNode }).children
      : children;
  const hasIcon = hasIconChild(iconSource);

  return (
    <Comp
      data-slot="button"
      data-variant={variant}
      data-size={size}
      className={cn(
        buttonVariants({ variant, size }),
        hasIcon && size && iconPadding[size],
        className,
      )}
      {...props}
    >
      {children}
    </Comp>
  );
}

export { Button, buttonVariants };
